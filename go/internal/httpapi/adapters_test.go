package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/context-broker/context-broker/internal/adapters"
	"github.com/context-broker/context-broker/internal/httpapi"
)

func taskByExternal(t *testing.T, api testAPI, source, externalID string) map[string]any {
	t.Helper()
	res := api.request("GET", "/v1/tasks?limit=100&source="+url.QueryEscape(source)+"&external_id="+url.QueryEscape(externalID), reqOpts{})
	if res.Status != 200 {
		t.Fatalf("list tasks source=%s external_id=%s: %d %v", source, externalID, res.Status, res.Body)
	}
	items := getSlice(res.Body["items"])
	if len(items) != 1 {
		t.Fatalf("expected exactly one task for (%s, %s), got %d: %v", source, externalID, len(items), items)
	}
	return getMap(items[0])
}

func TestHTTPPushAdapterUpsertLifecycle(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	poolID := getStr(pool["id"])

	pushBody := func(extra map[string]any) map[string]any {
		body := map[string]any{
			"source": "github", "external_id": "issue-7", "external_url": "https://github.com/acme/shop/issues/7",
			"pool_id": poolID, "title": "Fix login bug", "goal": "Login fails on empty password",
			"priority": 70, "value": 2, "capabilities": []any{"testing"},
			"verification": map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
			"metadata":     map[string]any{"repo": "shop", "labels": []any{"bug"}},
		}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}

	// Create.
	created := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Body: pushBody(nil)})
	if created.Status != 201 || getStr(created.Body["action"]) != "created" {
		t.Fatalf("create push=%d %v", created.Status, created.Body)
	}
	task := getMap(created.Body["task"])
	githubID := getStr(task["id"])
	if getStr(task["source"]) != "github" || getStr(task["external_id"]) != "issue-7" ||
		getStr(task["external_url"]) != "https://github.com/acme/shop/issues/7" ||
		getStr(task["status"]) != "ready" || getNum(task["priority"]) != 70 || getNum(task["revision"]) != 1 {
		t.Fatalf("created task=%v", task)
	}
	meta := getMap(task["external_metadata"])
	if getStr(meta["repo"]) != "shop" || len(getSlice(meta["labels"])) != 1 {
		t.Fatalf("external_metadata=%v", meta)
	}

	// Update queued task by the same (source, external_id).
	updated := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Body: pushBody(map[string]any{
		"title": "Fix login bug (updated)", "priority": 80,
		"external_url": "https://github.com/acme/shop/issues/7#updated",
		"metadata":     map[string]any{"repo": "shop", "labels": []any{"bug", "p1"}},
	})})
	if updated.Status != 200 || getStr(updated.Body["action"]) != "updated" {
		t.Fatalf("update push=%d %v", updated.Status, updated.Body)
	}
	task = getMap(updated.Body["task"])
	if getStr(task["id"]) != githubID || getStr(task["title"]) != "Fix login bug (updated)" || getNum(task["priority"]) != 80 || getNum(task["revision"]) != 2 {
		t.Fatalf("updated task=%v", task)
	}
	if labels := getSlice(getMap(task["external_metadata"])["labels"]); len(labels) != 2 {
		t.Fatalf("updated metadata=%v", task["external_metadata"])
	}
	listed := taskByExternal(t, api, "github", "issue-7")
	if getStr(listed["id"]) != githubID {
		t.Fatalf("list lookup returned %v", listed["id"])
	}

	// Same external_id under another source is an independent task.
	other := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Body: map[string]any{
		"source": "jira", "external_id": "issue-7", "pool_id": poolID, "title": "Jira task with same key", "priority": 10,
		"capabilities": []any{"testing"}, "verification": map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
	}})
	if other.Status != 201 || getStr(other.Body["action"]) != "created" {
		t.Fatalf("other source push=%d %v", other.Status, other.Body)
	}
	jiraID := getStr(getMap(other.Body["task"])["id"])
	if jiraID == githubID {
		t.Fatal("tasks from different sources must not collide")
	}

	// Regular control-plane tasks are source=api.
	manual := api.task(poolID, map[string]any{"title": "Manual task"})
	if getStr(manual["source"]) != "api" || manual["external_id"] != nil {
		t.Fatalf("manual task origin=%v", manual)
	}

	// Leasing: github task (priority 80) wins the fallback ordering.
	token, sid, _ := api.session([]string{poolID}, nil)
	next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "adapter-next-1"})
	if next.Status != 200 || getStr(next.Body["result"]) != "task" || getStr(getMap(next.Body["task"])["id"]) != githubID {
		t.Fatalf("next_task=%d %v", next.Status, next.Body)
	}
	lease := getMap(next.Body["lease"])
	leasedSnap := taskByExternal(t, api, "github", "issue-7")
	leasedRev := getNum(leasedSnap["revision"])
	if getStr(leasedSnap["status"]) != "leased" || leasedRev != 3 {
		t.Fatalf("leased snapshot=%v", leasedSnap)
	}

	// Updates must not rewrite a task that is already leased or finished.
	locked := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Body: pushBody(map[string]any{
		"title": "Should not overwrite leased task", "priority": 99,
	})})
	if locked.Status != 200 || getStr(locked.Body["action"]) != "unchanged" {
		t.Fatalf("leased push=%d %v", locked.Status, locked.Body)
	}
	lockedTask := getMap(locked.Body["task"])
	if getStr(lockedTask["title"]) != "Fix login bug (updated)" || getStr(lockedTask["status"]) != "leased" || getNum(lockedTask["revision"]) != leasedRev {
		t.Fatalf("leased task changed: %v (revision was %v)", lockedTask, leasedRev)
	}

	// External cancel revokes the active lease and cancels the task.
	cancelled := api.request("POST", "/v1/adapters/http/tasks/cancel", reqOpts{Body: map[string]any{
		"source": "github", "external_id": "issue-7", "reason": "closed upstream",
	}})
	if cancelled.Status != 200 || getStr(getMap(cancelled.Body["task"])["status"]) != "cancelled" {
		t.Fatalf("cancel external=%d %v", cancelled.Status, cancelled.Body)
	}
	leaseAfter := api.request("GET", "/v1/leases/"+getStr(lease["id"]), reqOpts{Token: token})
	if getStr(leaseAfter.Body["status"]) != "revoked" {
		t.Fatalf("lease after external cancel=%v", leaseAfter.Body)
	}
	afterCancel := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Body: pushBody(map[string]any{"title": "Should not reopen cancelled task"})})
	if afterCancel.Status != 200 || getStr(afterCancel.Body["action"]) != "unchanged" ||
		getStr(getMap(afterCancel.Body["task"])["status"]) != "cancelled" {
		t.Fatalf("push after cancel=%d %v", afterCancel.Status, afterCancel.Body)
	}
	missingCancel := api.request("POST", "/v1/adapters/http/tasks/cancel", reqOpts{Body: map[string]any{"source": "github", "external_id": "nope"}})
	if missingCancel.Status != 404 || errorCode(missingCancel) != "NOT_FOUND" {
		t.Fatalf("cancel missing=%d %v", missingCancel.Status, missingCancel.Body)
	}

	// Validation and authorization.
	badTitle := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Body: map[string]any{
		"source": "github", "external_id": "bad-1", "pool_id": poolID, "title": "",
	}})
	if badTitle.Status != 422 || errorCode(badTitle) != "VALIDATION_ERROR" {
		t.Fatalf("bad title=%d %v", badTitle.Status, badTitle.Body)
	}
	badSource := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Body: map[string]any{
		"source": "bad source!", "external_id": "bad-2", "pool_id": poolID, "title": "Bad source",
	}})
	if badSource.Status != 422 || errorCode(badSource) != "VALIDATION_ERROR" {
		t.Fatalf("bad source=%d %v", badSource.Status, badSource.Body)
	}
	unknownPool := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Body: map[string]any{
		"source": "github", "external_id": "bad-3", "pool_id": "pool_missing", "title": "No pool",
	}})
	if unknownPool.Status != 404 || errorCode(unknownPool) != "NOT_FOUND" {
		t.Fatalf("unknown pool=%d %v", unknownPool.Status, unknownPool.Body)
	}
	sessionPush := api.request("POST", "/v1/adapters/http/tasks", reqOpts{Token: token, Body: pushBody(nil)})
	if sessionPush.Status != 403 {
		t.Fatalf("session push=%d %v", sessionPush.Status, sessionPush.Body)
	}

	// Batch: partial failures are reported per item, duplicates within the
	// batch update the task created earlier in the same batch.
	batch := api.request("POST", "/v1/adapters/http/tasks/batch", reqOpts{Body: map[string]any{
		"source": "batchsrc",
		"tasks": []any{
			map[string]any{"external_id": "b-1", "pool_id": poolID, "title": "Batch task 1"},
			map[string]any{"external_id": "b-2", "pool_id": poolID, "title": ""},
			map[string]any{"external_id": "b-1", "pool_id": poolID, "title": "Batch task 1 updated"},
			map[string]any{"source": "other", "external_id": "o-1", "pool_id": poolID, "title": "Other source task", "priority": 10},
		},
	}})
	if batch.Status != 200 || getNum(batch.Body["created"]) != 2 || getNum(batch.Body["updated"]) != 1 ||
		getNum(batch.Body["unchanged"]) != 0 || getNum(batch.Body["failed"]) != 1 {
		t.Fatalf("batch=%d %v", batch.Status, batch.Body)
	}
	results := getSlice(batch.Body["results"])
	if len(results) != 4 || getStr(getMap(results[0])["action"]) != "created" ||
		getStr(getMap(results[1])["action"]) != "failed" ||
		getStr(getMap(getMap(results[1])["error"])["code"]) != "VALIDATION_ERROR" ||
		getStr(getMap(results[2])["action"]) != "updated" ||
		getStr(getMap(results[3])["action"]) != "created" ||
		getStr(getMap(getMap(results[3])["task"])["source"]) != "other" {
		t.Fatalf("batch results=%v", results)
	}
	bTask := taskByExternal(t, api, "batchsrc", "b-1")
	if getStr(bTask["title"]) != "Batch task 1 updated" {
		t.Fatalf("batch upsert title=%v", bTask["title"])
	}
	otherTask := taskByExternal(t, api, "other", "o-1")
	if getStr(otherTask["title"]) != "Other source task" {
		t.Fatalf("batch per-item source=%v", otherTask)
	}
	emptyBatch := api.request("POST", "/v1/adapters/http/tasks/batch", reqOpts{Body: map[string]any{"tasks": []any{}}})
	if emptyBatch.Status != 422 || errorCode(emptyBatch) != "VALIDATION_ERROR" {
		t.Fatalf("empty batch=%d %v", emptyBatch.Status, emptyBatch.Body)
	}

	// Adapter status endpoint works even without configured pull adapters.
	status := api.request("GET", "/v1/adapters", reqOpts{})
	if status.Status != 200 || len(getSlice(status.Body["adapters"])) != 0 {
		t.Fatalf("adapters status=%d %v", status.Status, status.Body)
	}
	if _, ok := getMap(status.Body["endpoints"])["http_push"].(string); !ok {
		t.Fatalf("adapters endpoints=%v", status.Body["endpoints"])
	}
	sessionStatus := api.request("GET", "/v1/adapters", reqOpts{Token: token})
	if sessionStatus.Status != 403 {
		t.Fatalf("session adapters status=%d", sessionStatus.Status)
	}
}

func TestHTTPPullAdapterImportsFeedAndManagerStatus(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	poolID := getStr(pool["id"])

	var mu sync.Mutex
	var feed string
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("X-Feed-Key") != "secret" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, feed)
	}))
	defer remote.Close()
	setFeed := func(s string) {
		mu.Lock()
		feed = s
		mu.Unlock()
	}

	cfg := adapters.HTTPConfig{
		Name: "tracker-http", PoolID: poolID, URL: remote.URL + "/feed", Source: "tracker",
		IntervalSeconds: 1, TimeoutSeconds: 2, TasksPath: "items",
		Headers: map[string]string{"X-Feed-Key": "secret"},
		FieldMap: map[string]string{
			"external_id": "key", "title": "fields.summary", "goal": "fields.description",
			"priority": "fields.score", "external_url": "url", "metadata": "meta",
		},
		Defaults: map[string]any{
			"capabilities": []any{"testing"},
			"verification": map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
			"value":        1.0, "priority": 40,
		},
	}

	setFeed(`{"items":[
		{"key":"JIRA-1","fields":{"summary":"Remote issue one","description":"Do one","score":80},"url":"https://tracker.example/JIRA-1","meta":{"team":"core"}},
		{"key":"JIRA-2","fields":{"summary":"Remote issue two","description":"Do two","score":55},"meta":{"team":"docs"}}
	]}`)
	poller, err := adapters.NewHTTPPoller(testSvc, cfg)
	if err != nil {
		t.Fatalf("new poller: %v", err)
	}
	ctx := context.Background()
	res, err := poller.PollOnce(ctx)
	if err != nil || res.Fetched != 2 || res.Created != 2 || res.Updated != 0 || res.Unchanged != 0 || res.Failed != 0 {
		t.Fatalf("first poll: %+v err=%v", res, err)
	}
	one := taskByExternal(t, api, "tracker", "JIRA-1")
	if getStr(one["title"]) != "Remote issue one" || getStr(one["goal"]) != "Do one" ||
		getNum(one["priority"]) != 80 || getNum(one["value"]) != 1 ||
		getStr(one["pool_id"]) != poolID || getStr(one["source"]) != "tracker" ||
		getStr(one["external_url"]) != "https://tracker.example/JIRA-1" ||
		getStr(getMap(one["external_metadata"])["team"]) != "core" ||
		getStr(getMap(one["verification"])["mode"]) != "evidence" ||
		getStr(getMap(getSlice(one["capabilities"])[0])) != "" {
		t.Fatalf("mapped JIRA-1=%v", one)
	}
	if caps := asStringSlice(one["capabilities"]); len(caps) != 1 || caps[0] != "testing" {
		t.Fatalf("mapped capabilities=%v", one["capabilities"])
	}
	two := taskByExternal(t, api, "tracker", "JIRA-2")
	if getStr(two["title"]) != "Remote issue two" || getNum(two["priority"]) != 55 || getNum(two["revision"]) != 1 {
		t.Fatalf("mapped JIRA-2=%v", two)
	}
	if _, exists := two["external_url"]; exists {
		t.Fatalf("JIRA-2 should not have external_url: %v", two["external_url"])
	}
	revTwo := getNum(two["revision"])
	revOne := getNum(one["revision"])

	// Second poll: one changed, one identical, one new. Identical items must
	// stay unchanged (no revision bump) and changed ready items are updated.
	setFeed(`{"items":[
		{"key":"JIRA-1","fields":{"summary":"Remote issue one v2","description":"Do one","score":90},"url":"https://tracker.example/JIRA-1","meta":{"team":"core"}},
		{"key":"JIRA-2","fields":{"summary":"Remote issue two","description":"Do two","score":55},"meta":{"team":"docs"}},
		{"key":"JIRA-3","fields":{"summary":"Remote issue three","description":"Do three","score":60},"meta":{"team":"data"}}
	]}`)
	res, err = poller.PollOnce(ctx)
	if err != nil || res.Fetched != 3 || res.Created != 1 || res.Updated != 1 || res.Unchanged != 1 || res.Failed != 0 {
		t.Fatalf("second poll: %+v err=%v", res, err)
	}
	one = taskByExternal(t, api, "tracker", "JIRA-1")
	if getStr(one["title"]) != "Remote issue one v2" || getNum(one["priority"]) != 90 || getNum(one["revision"]) != revOne+1 {
		t.Fatalf("updated JIRA-1=%v", one)
	}
	two = taskByExternal(t, api, "tracker", "JIRA-2")
	if getNum(two["revision"]) != revTwo {
		t.Fatalf("unchanged JIRA-2 revision=%v, want %v", two["revision"], revTwo)
	}
	three := taskByExternal(t, api, "tracker", "JIRA-3")
	if getStr(three["title"]) != "Remote issue three" {
		t.Fatalf("JIRA-3=%v", three)
	}

	// Malformed item does not block valid items in the same feed.
	setFeed(`{"items":[
		{"key":"JIRA-4","fields":{"summary":"Remote issue four","description":"Do four","score":50}},
		{"key":"JIRA-BAD","fields":{}}
	]}`)
	res, err = poller.PollOnce(ctx)
	if err != nil || res.Fetched != 2 || res.Created != 1 || res.Updated != 0 || res.Unchanged != 0 || res.Failed != 1 {
		t.Fatalf("third poll: %+v err=%v", res, err)
	}
	four := taskByExternal(t, api, "tracker", "JIRA-4")
	if getStr(four["title"]) != "Remote issue four" || getNum(four["priority"]) != 50 {
		t.Fatalf("JIRA-4=%v", four)
	}

	// Wrong credentials surface as a poll error.
	badCfg := cfg
	badCfg.Headers = map[string]string{"X-Feed-Key": "wrong"}
	badPoller, err := adapters.NewHTTPPoller(testSvc, badCfg)
	if err != nil {
		t.Fatalf("bad poller: %v", err)
	}
	if res, err = badPoller.PollOnce(ctx); err == nil || res.Fetched != 0 {
		t.Fatalf("expected fetch error, got res=%+v err=%v", res, err)
	}

	// Manager runs the poller in the background and exposes its status.
	mgrCtx, cancel := context.WithCancel(context.Background())
	mgr, err := adapters.NewManager(testSvc, adapters.Config{Adapters: []adapters.HTTPConfig{cfg}})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	mgr.Start(mgrCtx)
	deadline := time.Now().Add(4 * time.Second)
	var statuses []adapters.Status
	for {
		statuses = mgr.Statuses()
		if len(statuses) == 1 && statuses[0].LastRunAt != nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			mgr.Wait()
			t.Fatalf("adapter did not poll in time: %+v", statuses)
		}
		sleepMS(50)
	}
	cancel()
	mgr.Wait()
	st := statuses[0]
	if st.Name != "tracker-http" || st.Type != "http" || st.Source != "tracker" || !st.Enabled ||
		st.LastRunAt == nil || st.LastSuccessAt == nil || st.LastError != "" ||
		st.Fetched != 2 || st.Created != 0 || st.Updated != 0 || st.Unchanged != 1 || st.Failed != 1 {
		t.Fatalf("manager status=%+v", st)
	}

	// GET /v1/adapters reports configured adapters and their last run.
	appWithAdapters := &httpapi.App{Svc: testSvc, Cfg: testCfg, Adapters: mgr}
	srv := httptest.NewServer(appWithAdapters.Handler())
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/v1/adapters", nil)
	req.Header.Set("Authorization", "Bearer "+testAdmin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get adapters status: %v", err)
	}
	defer resp.Body.Close()
	body := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	list := getSlice(body["adapters"])
	if resp.StatusCode != 200 || len(list) != 1 {
		t.Fatalf("adapters endpoint=%d %v", resp.StatusCode, body)
	}
	entry := getMap(list[0])
	if getStr(entry["name"]) != "tracker-http" || getStr(entry["source"]) != "tracker" ||
		getNum(entry["fetched"]) != 2 || getNum(entry["failed"]) != 1 || entry["last_success_at"] == nil || entry["last_error"] != nil {
		t.Fatalf("adapter status entry=%v", entry)
	}
}
