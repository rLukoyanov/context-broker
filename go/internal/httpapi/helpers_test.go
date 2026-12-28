package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/context-broker/context-broker/internal/config"
	"github.com/context-broker/context-broker/internal/db"
	"github.com/context-broker/context-broker/internal/httpapi"
	"github.com/context-broker/context-broker/internal/service"
)

const (
	testDBName    = "context_broker_go_test"
	testDBURL     = "postgres://context_broker:context_broker@localhost:54329/context_broker_go_test?sslmode=disable"
	testAdmin     = "cb_adm_test_token"
	testWorkspace = "ws_test"
)

var (
	testPoolDB *pgxpool.Pool
	testSvc    *service.Service
	testServer *httptest.Server
	testCfg    config.Config
)

func TestMain(m *testing.M) {
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, "postgres://context_broker:context_broker@localhost:54329/postgres?sslmode=disable")
	if err != nil {
		fmt.Fprintf(os.Stderr, "test db admin connect: %v\n", err)
		os.Exit(1)
	}
	var exists bool
	if err := admin.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname=$1)", testDBName).Scan(&exists); err != nil {
		fmt.Fprintf(os.Stderr, "check test db: %v\n", err)
		os.Exit(1)
	}
	if !exists {
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+testDBName); err != nil {
			fmt.Fprintf(os.Stderr, "create test db: %v\n", err)
			os.Exit(1)
		}
	}
	admin.Close()

	testPoolDB, err = db.Open(ctx, testDBURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open test db: %v\n", err)
		os.Exit(1)
	}
	if err := db.Migrate(ctx, testPoolDB); err != nil {
		fmt.Fprintf(os.Stderr, "migrate test db: %v\n", err)
		os.Exit(1)
	}
	testCfg = config.Config{
		Env: "test", Host: "127.0.0.1", Port: 0, DatabaseURL: testDBURL,
		WorkspaceID: testWorkspace, AdminToken: testAdmin, IngestToken: "cb_ing_test_token", LeaseSweepInterval: 5000, AutoMigrate: true,
		ExpectedTurns: 6, ExpectedOutputTokens: 2500, RefreshTokenCap: 400,
		Pricing: config.Pricing{InputPerMillionUSD: 3, OutputPerMillionUSD: 15, CacheReadPerMillionUSD: 0.3, CacheWritePerMillionUSD: 3.75},
	}
	experiment, err := config.ParseExperiment(`{"enabled":true,"control_policy":"baseline","treatment_policy":"context","treatment_share":0.5,"window_hours":24,"guardrails":{"min_verified_tasks":2,"max_cvt_ratio":1.0,"min_pass_rate_delta":-0.05,"max_p95_wait_ratio":1.5}}`)
	if err != nil {
		fmt.Fprintf(os.Stderr, "test experiment config: %v\n", err)
		os.Exit(1)
	}
	testCfg.Experiment = experiment
	testCfg.LearnedPSuccess = config.LearnedPSuccessConfig{Mode: config.LearnedPSuccessBlend, PriorStrength: 4, MinSamples: 10}
	testSvc = service.New(testPoolDB, testCfg, nil)
	app := &httpapi.App{Svc: testSvc, Cfg: testCfg}
	testServer = httptest.NewServer(app.Handler())

	code := m.Run()
	testServer.Close()
	testSvc.Close()
	testPoolDB.Close()
	os.Exit(code)
}

func resetDB(t *testing.T) {
	t.Helper()
	_, err := testPoolDB.Exec(context.Background(), `TRUNCATE TABLE
		pull_adapters, session_handoffs, audit_log, idempotency_keys, usage_records, decisions, verifications, resource_locks, leases,
		session_manifest_entries, sessions, task_dependencies, tasks, artifact_versions,
		artifacts, pools, code_edges RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("reset db: %v", err)
	}
}

type apiResponse struct {
	Status int
	Body   map[string]any
}

type reqOpts struct {
	Token   string
	NoAuth  bool
	Body    any
	Headers map[string]string
}

type testAPI struct{ t *testing.T }

func (a testAPI) request(method, path string, opts reqOpts) apiResponse {
	a.t.Helper()
	var reader io.Reader
	if opts.Body != nil {
		b, err := json.Marshal(opts.Body)
		if err != nil {
			a.t.Fatalf("marshal request: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, testServer.URL+path, reader)
	if err != nil {
		a.t.Fatalf("new request: %v", err)
	}
	if !opts.NoAuth {
		token := opts.Token
		if token == "" {
			token = testAdmin
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if opts.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range opts.Headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	body := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			a.t.Fatalf("%s %s: invalid JSON response %q: %v", method, path, string(raw), err)
		}
	}
	return apiResponse{Status: res.StatusCode, Body: body}
}

func (a testAPI) artifact(ref, version string, opts map[string]any) map[string]any {
	a.t.Helper()
	body := map[string]any{
		"ref": ref, "kind": "file", "version": version, "size_tokens": 1000,
		"content": "content of " + ref + " @ " + version + "\n", "content_type": "text/plain",
		"acl": []any{"team:backend"}, "trust": "source_code",
	}
	for k, v := range opts {
		body[k] = v
	}
	res := a.request("POST", "/v1/artifacts/versions", reqOpts{Body: body})
	if res.Status != 200 {
		a.t.Fatalf("artifact failed: %d %v", res.Status, res.Body)
	}
	return res.Body
}

func randomName(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, rand.Intn(1_000_000))
}

var poolDefaults = map[string]any{
	"name": "pool-default", "allowed_capabilities": []any{"repo:shop", "lang:go"},
	"allowed_models": []any{"anthropic/*"}, "max_active_leases": 4, "per_session_max_leases": 1,
	"lease_ttl_seconds": 60, "lease_max_seconds": 120, "default_max_failures": 3, "max_releases_per_task": 3,
}

func (a testAPI) pool(overrides map[string]any) map[string]any {
	a.t.Helper()
	body := map[string]any{"name": randomName("pool")}
	for k, v := range poolDefaults {
		body[k] = v
	}
	for k, v := range overrides {
		body[k] = v
	}
	res := a.request("POST", "/v1/pools", reqOpts{Body: body})
	if res.Status != 201 {
		a.t.Fatalf("pool failed: %d %v", res.Status, res.Body)
	}
	return res.Body
}

var taskAgentCapabilities = []any{"repo:shop", "lang:go", "testing"}

func (a testAPI) task(poolID string, overrides map[string]any) map[string]any {
	a.t.Helper()
	body := map[string]any{
		"pool_id": poolID, "title": randomName("task"), "goal": "test goal", "priority": 50, "value": 1,
		"capabilities": []any{"testing"},
		"verification": map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
	}
	for k, v := range overrides {
		body[k] = v
	}
	res := a.request("POST", "/v1/tasks", reqOpts{Body: body})
	if res.Status != 201 {
		a.t.Fatalf("task failed: %d %v", res.Status, res.Body)
	}
	return res.Body
}

func (a testAPI) session(poolIDs []string, overrides map[string]any) (token string, sessionID string, raw map[string]any) {
	a.t.Helper()
	ids := make([]any, len(poolIDs))
	for i, id := range poolIDs {
		ids[i] = id
	}
	body := map[string]any{
		"agent": map[string]any{
			"key": "test-agent", "name": "test-agent-1", "capabilities": taskAgentCapabilities,
			"provider": "anthropic", "model": "claude-test",
		},
		"pool_ids": ids, "acl_subjects": []any{"team:backend"},
		"context_window_tokens": 100000, "reserved_output_tokens": 8000, "telemetry_mode": "snapshot",
		"budget": map[string]any{"limit_usd": 10, "hard_limit": true},
	}
	for k, v := range overrides {
		body[k] = v
	}
	res := a.request("POST", "/v1/sessions", reqOpts{Body: body})
	if res.Status != 201 {
		a.t.Fatalf("session failed: %d %v", res.Status, res.Body)
	}
	token = getStr(res.Body["session_token"])
	sess := getMap(res.Body["session"])
	sessionID = getStr(sess["id"])
	return token, sessionID, res.Body
}

func (a testAPI) nextTask(token, sessionID string, overrides map[string]any, headers map[string]string) apiResponse {
	a.t.Helper()
	body := map[string]any{"wait_seconds": 0}
	for k, v := range overrides {
		body[k] = v
	}
	return a.request("POST", "/v1/sessions/"+sessionID+"/next-task", reqOpts{Token: token, Body: body, Headers: headers})
}

func getMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func getSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func getStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func getNum(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case json.Number:
		f, _ := n.Float64()
		return f
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}

func getBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func mapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func containsString(list []any, want string) bool {
	for _, item := range list {
		if s, ok := item.(string); ok && s == want {
			return true
		}
	}
	return false
}

func containsStrSlice(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func asStringSlice(v any) []string {
	arr := getSlice(v)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		out = append(out, getStr(item))
	}
	return out
}

func jsonEqual(t *testing.T, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("not equal:\n got: %s\nwant: %s", g, w)
	}
}

func mustEqual(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func errorCode(res apiResponse) string {
	return getStr(getMap(res.Body["error"])["code"])
}

func errorDetails(res apiResponse) map[string]any {
	return getMap(getMap(res.Body["error"])["details"])
}

func sleepMS(ms int) { time.Sleep(time.Duration(ms) * time.Millisecond) }

var _ = strings.TrimSpace
