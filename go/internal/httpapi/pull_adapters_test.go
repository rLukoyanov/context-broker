package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/context-broker/context-broker/internal/adapters"
	"github.com/context-broker/context-broker/internal/httpapi"
)

func pullAdapterBody(poolID, name, typ, url string) map[string]any {
	return map[string]any{
		"name": name, "type": typ, "pool_id": poolID, "url": url,
		"headers":          map[string]any{"Authorization": "Bearer super-secret-token"},
		"interval_seconds": 15,
		"defaults": map[string]any{
			"capabilities": []any{"testing"},
			"verification": map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
		},
	}
}

func TestPullAdapterCRUDNormalizationAndSecretMasking(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	poolID := getStr(pool["id"])

	created := api.request("POST", "/v1/adapters/pull", reqOpts{Body: pullAdapterBody(poolID, "gh-shop", "github", "https://api.github.com/repos/acme/shop/issues?state=open")})
	if created.Status != 201 {
		t.Fatalf("create pull adapter=%d %v", created.Status, created.Body)
	}
	adapter := created.Body
	id := getStr(adapter["id"])
	if !strings.HasPrefix(id, "adp_") || getStr(adapter["name"]) != "gh-shop" || getStr(adapter["type"]) != "github" ||
		getStr(adapter["source"]) != "github" || getStr(adapter["method"]) != "GET" || getStr(adapter["tasks_path"]) != "." ||
		getNum(adapter["interval_seconds"]) != 15 || getNum(adapter["timeout_seconds"]) != 10 ||
		!getBool(adapter["enabled"]) || getNum(adapter["revision"]) != 1 {
		t.Fatalf("normalized adapter=%v", adapter)
	}
	if hs := asStringSlice(adapter["headers_set"]); len(hs) != 1 || hs[0] != "Authorization" {
		t.Fatalf("headers_set=%v", adapter["headers_set"])
	}
	raw, _ := json.Marshal(created.Body)
	if strings.Contains(string(raw), "super-secret-token") {
		t.Fatalf("secret header value leaked in API response: %s", raw)
	}
	if caps := getSlice(getMap(adapter["defaults"])["capabilities"]); len(caps) != 1 || getStr(caps[0]) != "testing" {
		t.Fatalf("defaults=%v", adapter["defaults"])
	}

	list := api.request("GET", "/v1/adapters/pull", reqOpts{})
	if list.Status != 200 || len(getSlice(list.Body["items"])) != 1 {
		t.Fatalf("list=%d %v", list.Status, list.Body)
	}
	got := api.request("GET", "/v1/adapters/pull/"+id, reqOpts{})
	if got.Status != 200 || getStr(got.Body["id"]) != id {
		t.Fatalf("get=%d %v", got.Status, got.Body)
	}
	// Session token cannot manage adapters.
	tok, _, _ := api.session([]string{poolID}, nil)
	if denied := api.request("GET", "/v1/adapters/pull", reqOpts{Token: tok}); denied.Status != 403 {
		t.Fatalf("session list=%d %v", denied.Status, denied.Body)
	}
	if denied := api.request("POST", "/v1/adapters/pull", reqOpts{Token: tok, Body: pullAdapterBody(poolID, "nope", "http", "https://example.com/feed")}); denied.Status != 403 {
		t.Fatalf("session create=%d %v", denied.Status, denied.Body)
	}

	// Validation: unknown connector type, bad URL, duplicate name, missing pool.
	if bad := api.request("POST", "/v1/adapters/pull", reqOpts{Body: pullAdapterBody(poolID, "bad-type", "trello", "https://example.com/x")}); bad.Status != 422 || errorCode(bad) != "VALIDATION_ERROR" {
		t.Fatalf("bad type=%d %v", bad.Status, bad.Body)
	}
	if bad := api.request("POST", "/v1/adapters/pull", reqOpts{Body: pullAdapterBody(poolID, "bad-url", "http", "ftp://example.com/x")}); bad.Status != 422 {
		t.Fatalf("bad url=%d %v", bad.Status, bad.Body)
	}
	if dup := api.request("POST", "/v1/adapters/pull", reqOpts{Body: pullAdapterBody(poolID, "gh-shop", "http", "https://example.com/feed")}); dup.Status != 409 || errorCode(dup) != "ADAPTER_NAME_CONFLICT" {
		t.Fatalf("duplicate=%d %v", dup.Status, dup.Body)
	}
	if missing := api.request("POST", "/v1/adapters/pull", reqOpts{Body: pullAdapterBody("pool_missing", "x", "http", "https://example.com/feed")}); missing.Status != 404 {
		t.Fatalf("missing pool=%d %v", missing.Status, missing.Body)
	}

	// Update with omitted headers preserves the stored Authorization secret.
	updateBody := pullAdapterBody(poolID, "gh-shop-renamed", "github", "https://api.github.com/repos/acme/shop/issues?state=open")
	delete(updateBody, "headers")
	updateBody["enabled"] = false
	updated := api.request("PUT", "/v1/adapters/pull/"+id, reqOpts{Body: updateBody})
	if updated.Status != 200 || getStr(updated.Body["name"]) != "gh-shop-renamed" || getBool(updated.Body["enabled"]) ||
		getNum(updated.Body["revision"]) != 2 {
		t.Fatalf("update=%d %v", updated.Status, updated.Body)
	}
	if hs := asStringSlice(updated.Body["headers_set"]); len(hs) != 1 || hs[0] != "Authorization" {
		t.Fatalf("headers should be preserved, got %v", updated.Body["headers_set"])
	}
	rows, err := testSvc.ListPullAdaptersForManager(context.Background())
	if err != nil || len(rows) != 1 || rows[0].Headers["Authorization"] != "Bearer super-secret-token" {
		t.Fatalf("stored headers=%+v err=%v", rows, err)
	}
	// Explicit empty headers object clears the stored secret.
	clearBody := pullAdapterBody(poolID, "gh-shop-renamed", "github", "https://api.github.com/repos/acme/shop/issues?state=open")
	clearBody["headers"] = map[string]any{}
	cleared := api.request("PUT", "/v1/adapters/pull/"+id, reqOpts{Body: clearBody})
	if cleared.Status != 200 || len(asStringSlice(cleared.Body["headers_set"])) != 0 {
		t.Fatalf("clear headers=%d %v", cleared.Status, cleared.Body)
	}
	rows, _ = testSvc.ListPullAdaptersForManager(context.Background())
	if len(rows) != 1 || len(rows[0].Headers) != 0 {
		t.Fatalf("headers not cleared: %+v", rows)
	}

	// GET /v1/adapters lists stored adapter even without a running manager.
	statuses := api.request("GET", "/v1/adapters", reqOpts{})
	items := getSlice(statuses.Body["adapters"])
	if statuses.Status != 200 || len(items) != 1 || getStr(getMap(items[0])["id"]) != id ||
		!getBool(getMap(items[0])["managed"]) || getBool(getMap(items[0])["enabled"]) {
		t.Fatalf("adapters list=%d %v", statuses.Status, statuses.Body)
	}

	del := api.request("DELETE", "/v1/adapters/pull/"+id, reqOpts{})
	if del.Status != 200 || !getBool(del.Body["deleted"]) {
		t.Fatalf("delete=%d %v", del.Status, del.Body)
	}
	if missing := api.request("GET", "/v1/adapters/pull/"+id, reqOpts{}); missing.Status != 404 {
		t.Fatalf("get after delete=%d %v", missing.Status, missing.Body)
	}
}

func srvJSON(t *testing.T, srv *httptest.Server, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, srv.URL+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	raw, _ := io.ReadAll(res.Body)
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

func TestManagedPullAdapterLifecycleInManager(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(map[string]any{"allowed_capabilities": []any{"repo:shop", "lang:go"}})
	poolID := getStr(pool["id"])

	var mu sync.Mutex
	feedTasks := []any{map[string]any{"external_id": "FEED-1", "title": "Feed one", "goal": "do one", "priority": 50}}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Feed-Key") != "feed-secret" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": feedTasks})
	}))
	defer remote.Close()

	mgrCtx, cancel := context.WithCancel(context.Background())
	mgr, err := adapters.NewManager(testSvc, adapters.Config{})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	mgr.Start(mgrCtx)
	defer func() { cancel(); mgr.Wait() }()
	app := &httpapi.App{Svc: testSvc, Cfg: testCfg, Adapters: mgr}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	// Create disabled adapter: manager syncs it (visible in statuses) but does
	// not start the polling loop.
	createBody := map[string]any{
		"name": "feed-ui", "type": "http", "pool_id": poolID, "url": remote.URL,
		"source": "feedsrc", "tasks_path": "items", "interval_seconds": 3600,
		"headers": map[string]any{"X-Feed-Key": "feed-secret"}, "enabled": false,
		"defaults": map[string]any{
			"capabilities": []any{"testing"},
			"verification": map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
		},
	}
	st, created := srvJSON(t, srv, "POST", "/v1/adapters/pull", testAdmin, createBody)
	if st != 201 {
		t.Fatalf("create=%d %v", st, created)
	}
	id := getStr(created["id"])
	st, statuses := srvJSON(t, srv, "GET", "/v1/adapters", testAdmin, nil)
	if st != 200 {
		t.Fatalf("adapters=%d %v", st, statuses)
	}
	list := getSlice(statuses["adapters"])
	if len(list) != 1 || getStr(getMap(list[0])["id"]) != id || getBool(getMap(list[0])["enabled"]) {
		t.Fatalf("adapters after create disabled=%v", list)
	}
	// Disabled adapter has not imported anything yet.
	st, tasks := srvJSON(t, srv, "GET", "/v1/tasks?source=feedsrc", testAdmin, nil)
	if st != 200 || len(getSlice(tasks["items"])) != 0 {
		t.Fatalf("tasks before run=%d %v", st, tasks)
	}

	// Run-now performs a synchronous poll.
	st, run := srvJSON(t, srv, "POST", "/v1/adapters/pull/"+id+"/run", testAdmin, nil)
	if st != 200 || getNum(run["fetched"]) != 1 || getNum(run["created"]) != 1 || getNum(run["failed"]) != 0 || run["last_error"] != nil {
		t.Fatalf("run=%d %v", st, run)
	}
	st, tasks = srvJSON(t, srv, "GET", "/v1/tasks?source=feedsrc&external_id=FEED-1", testAdmin, nil)
	items := getSlice(tasks["items"])
	if st != 200 || len(items) != 1 || getStr(getMap(items[0])["title"]) != "Feed one" {
		t.Fatalf("imported task=%d %v", st, tasks)
	}
	taskID := getStr(getMap(items[0])["id"])
	// Second run is idempotent (unchanged, no duplicate task).
	st, run2 := srvJSON(t, srv, "POST", "/v1/adapters/pull/"+id+"/run", testAdmin, nil)
	if st != 200 || getNum(run2["unchanged"]) != 1 || getNum(run2["created"]) != 0 {
		t.Fatalf("run2=%d %v", st, run2)
	}

	// Enable the adapter with an updated feed: handler Sync starts a poller
	// (immediate first poll), so FEED-2 appears without calling /run.
	mu.Lock()
	feedTasks = append(feedTasks, map[string]any{"external_id": "FEED-2", "title": "Feed two", "goal": "do two", "priority": 40})
	mu.Unlock()
	enableBody := map[string]any{
		"name": "feed-ui", "type": "http", "pool_id": poolID, "url": remote.URL,
		"source": "feedsrc", "tasks_path": "items", "interval_seconds": 3600,
		"enabled": true,
		"defaults": map[string]any{
			"capabilities": []any{"testing"},
			"verification": map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
		},
	}
	st, updated := srvJSON(t, srv, "PUT", "/v1/adapters/pull/"+id, testAdmin, enableBody)
	if st != 200 || !getBool(updated["enabled"]) || len(asStringSlice(updated["headers_set"])) != 1 {
		t.Fatalf("enable=%d %v", st, updated)
	}
	deadline := time.Now().Add(4 * time.Second)
	imported2 := false
	for time.Now().Before(deadline) {
		st, tasks = srvJSON(t, srv, "GET", "/v1/tasks?source=feedsrc&external_id=FEED-2", testAdmin, nil)
		if st == 200 && len(getSlice(tasks["items"])) == 1 {
			imported2 = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !imported2 {
		t.Fatalf("FEED-2 was not imported by managed poller; tasks=%v", tasks)
	}
	// Status reflects polling results.
	st, statuses = srvJSON(t, srv, "GET", "/v1/adapters", testAdmin, nil)
	list = getSlice(statuses["adapters"])
	if st != 200 || len(list) != 1 || !getBool(getMap(list[0])["enabled"]) || getMap(list[0])["last_success_at"] == nil ||
		getNum(getMap(list[0])["fetched"]) < 1 || getNum(getMap(list[0])["created"]) < 1 {
		t.Fatalf("status after enable=%d %v", st, list)
	}
	if getStr(getMap(list[0])["source"]) != "feedsrc" || !getBool(getMap(list[0])["managed"]) {
		t.Fatalf("status fields=%v", list[0])
	}

	// Delete removes adapter from manager statuses; already imported tasks stay.
	st, del := srvJSON(t, srv, "DELETE", "/v1/adapters/pull/"+id, testAdmin, nil)
	if st != 200 || !getBool(del["deleted"]) {
		t.Fatalf("delete=%d %v", st, del)
	}
	st, statuses = srvJSON(t, srv, "GET", "/v1/adapters", testAdmin, nil)
	if st != 200 || len(getSlice(statuses["adapters"])) != 0 {
		t.Fatalf("status after delete=%d %v", st, statuses)
	}
	if st, out := srvJSON(t, srv, "GET", "/v1/tasks/"+taskID, testAdmin, nil); st != 200 || getStr(out["title"]) != "Feed one" {
		t.Fatalf("task kept after adapter delete=%d %v", st, out)
	}
}

func TestOpenSpecManagedAdapterImportsTasks(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(map[string]any{"allowed_capabilities": []any{"repo:shop", "lang:go"}})
	poolID := getStr(pool["id"])
	art := api.artifact("repo://osproj/src/auth.js", "v1", map[string]any{"size_tokens": 1800})
	artID := getStr(getMap(art["artifact"])["id"])
	root := t.TempDir()
	changeDir := filepath.Join(root, "openspec", "changes", "add-login")
	if err := os.MkdirAll(changeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(changeDir, "proposal.md"), []byte("# add-login\n\nAdd a login form and validate empty passwords.\n"), 0o644)
	tasksFile := filepath.Join(changeDir, "tasks.md")
	_ = os.WriteFile(tasksFile, []byte("## 1. Setup\n- [ ] 1.1 Add login form in `src/auth.js`\n- [x] 1.2 Done already\n- [ ] 1.3 Wire validation\n"), 0o644)

	mgrCtx, cancel := context.WithCancel(context.Background())
	mgr, err := adapters.NewManager(testSvc, adapters.Config{})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	mgr.Start(mgrCtx)
	defer func() { cancel(); mgr.Wait() }()
	app := &httpapi.App{Svc: testSvc, Cfg: testCfg, Adapters: mgr}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	body := map[string]any{
		"name": "openspec-login", "type": "openspec", "pool_id": poolID, "path": root,
		"interval_seconds": 3600,
		"defaults": map[string]any{
			"capabilities": []any{"testing"},
			"verification": map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
		},
	}
	st, created := srvJSON(t, srv, "POST", "/v1/adapters/pull", testAdmin, body)
	if st != 201 || getStr(created["type"]) != "openspec" || getStr(created["source"]) != "openspec" ||
		getStr(created["path"]) != root || getStr(created["url"]) != "" || getStr(created["method"]) != "GET" {
		t.Fatalf("create openspec adapter=%d %v", st, created)
	}
	id := getStr(created["id"])
	deadline := time.Now().Add(4 * time.Second)
	var tasks map[string]any
	for time.Now().Before(deadline) {
		st, tasks = srvJSON(t, srv, "GET", "/v1/tasks?source=openspec&limit=20", testAdmin, nil)
		if st == 200 && len(getSlice(tasks["items"])) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	items := getSlice(tasks["items"])
	if st != 200 || len(items) != 2 {
		t.Fatalf("openspec tasks=%d %v", st, tasks)
	}
	byExternal := map[string]map[string]any{}
	for _, raw := range items {
		it := getMap(raw)
		byExternal[getStr(it["external_id"])] = it
	}
	t1, t3 := byExternal["add-login:1.1"], byExternal["add-login:1.3"]
	if t1 == nil || t3 == nil || getStr(t1["title"]) != "Add login form in src/auth.js" || getStr(t3["title"]) != "Wire validation" ||
		!strings.Contains(getStr(t1["goal"]), "validate empty passwords") ||
		getStr(getMap(t1["external_metadata"])["openspec_change"]) != "add-login" ||
		getStr(getMap(t1["external_metadata"])["openspec_task"]) != "1.1" {
		t.Fatalf("imported openspec tasks=%v", items)
	}
	// File reference in the task is matched to the registered artifact:
	// context_needs and write_scope are attached automatically for routing.
	needs := getSlice(t1["context_needs"])
	if len(needs) != 1 || getStr(getMap(needs[0])["artifact_id"]) != artID ||
		getStr(getMap(needs[0])["necessity"]) != "must" || getStr(getMap(needs[0])["operation"]) != "edit" {
		t.Fatalf("openspec context_needs=%v want artifact %s", t1["context_needs"], artID)
	}
	if ws := asStringSlice(t1["write_scope"]); len(ws) != 1 || ws[0] != "src/auth.js" {
		t.Fatalf("openspec write_scope=%v", t1["write_scope"])
	}
	if files := asStringSlice(getMap(t1["external_metadata"])["openspec_files"]); len(files) != 1 || files[0] != "src/auth.js" {
		t.Fatalf("openspec_files metadata=%v", getMap(t1["external_metadata"])["openspec_files"])
	}
	if _, ok := byExternal["add-login:1.2"]; ok {
		t.Fatalf("checked task was imported: %v", items)
	}

	// Add a new unchecked task and run the adapter again: idempotent + new item.
	f, err := os.OpenFile(tasksFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("- [ ] 2.1 Add tests for empty password\n")
	_ = f.Close()
	st, run := srvJSON(t, srv, "POST", "/v1/adapters/pull/"+id+"/run", testAdmin, nil)
	if st != 200 || getNum(run["fetched"]) != 3 || getNum(run["created"]) != 1 || getNum(run["unchanged"]) != 2 || getNum(run["failed"]) != 0 {
		t.Fatalf("openspec run=%d %v", st, run)
	}
	st, tasks = srvJSON(t, srv, "GET", "/v1/tasks?source=openspec&limit=20", testAdmin, nil)
	if st != 200 || len(getSlice(tasks["items"])) != 3 {
		t.Fatalf("tasks after second run=%d %v", st, tasks)
	}
	// Validation: path is required for type=openspec.
	if bad := api.request("POST", "/v1/adapters/pull", reqOpts{Body: map[string]any{"name": "bad-os", "type": "openspec", "pool_id": poolID}}); bad.Status != 422 {
		t.Fatalf("missing path validation=%d %v", bad.Status, bad.Body)
	}
}
