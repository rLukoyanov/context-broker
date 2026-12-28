package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/context-broker/context-broker/internal/config"
	"github.com/context-broker/context-broker/internal/db"
	"github.com/context-broker/context-broker/internal/httpapi"
	"github.com/context-broker/context-broker/internal/service"
)

// cb-report runs a deterministic demo scenario through the real HTTP API,
// saves the resulting pool/task/decision/metrics data as JSON and renders
// dependency-free SVG charts (plus an HTML gallery) into -out.
func main() {
	outDir := flag.String("out", "../results", "directory for report.json, charts and index.html")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))
	ctx := context.Background()
	cfg, err := config.Load()
	must("config", err)
	cfg.WorkspaceID = fmt.Sprintf("ws_report_%d", time.Now().UnixNano())
	must("ensure report database", ensureDatabase(ctx, cfg.DatabaseURL))
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	must("database", err)
	defer pool.Close()
	must("migrate", db.Migrate(ctx, pool))
	svc := service.New(pool, cfg, nil)
	defer svc.Close()
	server := httptest.NewServer((&httpapi.App{Svc: svc, Cfg: cfg}).Handler())
	defer server.Close()
	api := &client{base: server.URL, token: cfg.AdminToken, ctx: ctx}

	rep := runScenario(api, cfg.WorkspaceID)
	must("mkdir", os.MkdirAll(filepath.Join(*outDir, "charts"), 0o755))
	writeJSON(filepath.Join(*outDir, "report.json"), rep)
	must("chart1", os.WriteFile(filepath.Join(*outDir, "charts", "tasks_by_status.svg"), []byte(chartTasksByStatus(rep)), 0o644))
	must("chart2", os.WriteFile(filepath.Join(*outDir, "charts", "pool_tasks.svg"), []byte(chartPoolTasks(rep)), 0o644))
	must("chart3", os.WriteFile(filepath.Join(*outDir, "charts", "decision_candidates.svg"), []byte(chartDecisionCandidates(rep)), 0o644))
	must("chart4", os.WriteFile(filepath.Join(*outDir, "charts", "score_breakdown.svg"), []byte(chartScoreBreakdown(rep)), 0o644))
	must("chart5", os.WriteFile(filepath.Join(*outDir, "charts", "metrics_dashboard.svg"), []byte(chartMetricsDashboard(rep)), 0o644))
	must("index", os.WriteFile(filepath.Join(*outDir, "index.html"), []byte(indexHTML(rep)), 0o644))
	fmt.Printf("report written to %s (workspace %s)\n", *outDir, rep.WorkspaceID)
}

func must(step string, err error) {
	if err != nil {
		slog.Error("cb-report failed", "step", step, "error", err)
		os.Exit(1)
	}
}

// ---------- HTTP client ----------

type client struct {
	base  string
	token string
	ctx   context.Context
}

func (c *client) do(method, path string, body any) (int, map[string]any) {
	c.mustDo(method, path, body)
	return 0, nil
}

func (c *client) mustDo(method, path string, body any) map[string]any {
	status, out := c.try(method, path, body)
	if status < 200 || status >= 300 {
		must(method+" "+path, fmt.Errorf("status=%d body=%v", status, out))
	}
	return out
}

func (c *client) try(method, path string, body any) (int, map[string]any) {
	var reader io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(c.ctx, method, c.base+path, reader)
	must("new request", err)
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	must(method+" "+path, err)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

func writeJSON(path string, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	must("write "+path, os.WriteFile(path, b, 0o644))
}

// ---------- Scenario ----------

type poolSummary struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Enabled         bool           `json:"enabled"`
	FairnessGroup   *string        `json:"fairness_group"`
	MaxActiveLeases int            `json:"max_active_leases"`
	QuotaWeight     float64        `json:"quota_weight"`
	TaskCounts      map[string]int `json:"task_counts"`
}

type taskSummary struct {
	ID              string  `json:"id"`
	PoolID          string  `json:"pool_id"`
	PoolName        string  `json:"pool_name"`
	Title           string  `json:"title"`
	Status          string  `json:"status"`
	Priority        int     `json:"priority"`
	Value           float64 `json:"value"`
	AttemptsStarted int     `json:"attempts_started"`
	Failures        int     `json:"failures"`
	Releases        int     `json:"releases"`
	FailuresLeft    int     `json:"failures_remaining"`
	Verification    string  `json:"verification_mode"`
	ContextNeeds    int     `json:"context_needs"`
}

type decisionCandidate struct {
	TaskID      string         `json:"task_id"`
	TaskTitle   string         `json:"task_title"`
	PoolName    string         `json:"pool_name"`
	Rank        int            `json:"rank"`
	Chosen      bool           `json:"chosen"`
	Score       float64        `json:"score"`
	Fallback    bool           `json:"fallback"`
	ReasonCodes []string       `json:"reason_codes"`
	Components  map[string]any `json:"components,omitempty"`
}

type decisionSummary struct {
	ID               string              `json:"id"`
	SessionLabel     string              `json:"session_label"`
	Result           string              `json:"result"`
	SelectedTaskID   string              `json:"selected_task_id"`
	SelectedTask     string              `json:"selected_task"`
	Fallback         bool                `json:"fallback"`
	ReasonCodes      []string            `json:"reason_codes"`
	ManifestRevision int                 `json:"manifest_revision"`
	Candidates       []decisionCandidate `json:"candidates"`
	CreatedAt        string              `json:"created_at"`
}

type eventSummary struct {
	Step   string `json:"step"`
	Detail string `json:"detail"`
	Task   string `json:"task,omitempty"`
	Status string `json:"status,omitempty"`
}

type reportData struct {
	GeneratedAt   string            `json:"generated_at"`
	WorkspaceID   string            `json:"workspace_id"`
	Pools         []poolSummary     `json:"pools"`
	Tasks         []taskSummary     `json:"tasks"`
	Decisions     []decisionSummary `json:"decisions"`
	Metrics       map[string]any    `json:"metrics"`
	MetricsByPool map[string]any    `json:"metrics_by_pool"`
	Timeline      []eventSummary    `json:"timeline"`
}

func runScenario(api *client, workspaceID string) *reportData {
	rep := &reportData{GeneratedAt: time.Now().UTC().Format(time.RFC3339), WorkspaceID: workspaceID}

	// Artifacts.
	foo := api.mustDo("POST", "/v1/artifacts/versions", map[string]any{
		"ref": "repo://shop/foo.go", "kind": "file", "version": "v1", "size_tokens": 1800,
		"content": "package shop\n\nfunc Foo(x int) int {\n\treturn x + 1\n}\n", "content_type": "text/plain",
		"acl": []any{"team:backend"}, "trust": "source_code",
	})
	test := api.mustDo("POST", "/v1/artifacts/versions", map[string]any{
		"ref": "repo://shop/foo_test.go", "kind": "file", "version": "v1", "size_tokens": 2100,
		"content": "package shop\n\n// TestFoo validates Foo behavior.\n", "content_type": "text/plain",
		"acl": []any{"team:backend"}, "trust": "source_code",
	})
	docsV1 := api.mustDo("POST", "/v1/artifacts/versions", map[string]any{
		"ref": "repo://shop/docs/architecture.md", "kind": "doc", "version": "v1", "size_tokens": 900,
		"content": "# Architecture\n\nOld description of the handler pipeline.\n", "content_type": "text/markdown",
		"acl": []any{"team:backend"}, "trust": "derived",
	})
	_ = docsV1
	api.mustDo("POST", "/v1/artifacts/versions", map[string]any{
		"ref": "repo://shop/docs/architecture.md", "kind": "doc", "version": "v2", "size_tokens": 1000,
		"content": "# Architecture\n\nUpdated description of the retrying handler pipeline.\n", "content_type": "text/markdown",
		"acl": []any{"team:backend"}, "trust": "derived",
	})
	bar := api.mustDo("POST", "/v1/artifacts/versions", map[string]any{
		"ref": "repo://shop/bar.go", "kind": "file", "version": "v1", "size_tokens": 20000,
		"content": "package shop\n\n// Large unrelated module.\n", "content_type": "text/plain",
		"acl": []any{"team:backend"}, "trust": "source_code",
	})
	fooID := nestedStr(foo, "artifact", "id")
	testID := nestedStr(test, "artifact", "id")
	docsID := nestedStr(docsV1, "artifact", "id")
	barID := nestedStr(bar, "artifact", "id")

	// Pools.
	backendPool := api.mustDo("POST", "/v1/pools", map[string]any{
		"name": "backend-core", "description": "Go backend maintenance pool",
		"allowed_capabilities": []any{"repo:shop", "lang:go", "testing"}, "allowed_models": []any{"anthropic/*"},
		"max_active_leases": 4, "per_session_max_leases": 1, "lease_ttl_seconds": 60, "lease_max_seconds": 120,
		"default_max_failures": 3, "max_releases_per_task": 3, "fairness_group": "platform", "quota_weight": 1,
	})
	dataPool := api.mustDo("POST", "/v1/pools", map[string]any{
		"name": "data-pipeline", "description": "SQL migration and backfill tasks",
		"allowed_capabilities": []any{"data:etl", "sql"}, "allowed_models": []any{"anthropic/*"},
		"max_active_leases": 2, "per_session_max_leases": 1, "lease_ttl_seconds": 60, "lease_max_seconds": 120,
		"default_max_failures": 2, "max_releases_per_task": 3, "fairness_group": "data", "quota_weight": 2,
	})
	backendPoolID := str(backendPool["id"])
	dataPoolID := str(dataPool["id"])

	evidence := map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}}
	// Backend tasks.
	hot := api.mustDo("POST", "/v1/tasks", map[string]any{
		"pool_id": backendPoolID, "title": "Write foo tests", "goal": "Cover foo.go edge cases with unit tests",
		"priority": 55, "value": 3, "capabilities": []any{"testing"},
		"acceptance_criteria": []any{"go test ./... passes", "coverage of Foo above 90%"},
		"context_needs": []any{
			map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"},
			map[string]any{"artifact_id": testID, "necessity": "must", "operation": "edit"},
		},
		"verification": evidence,
	})
	cold := api.mustDo("POST", "/v1/tasks", map[string]any{
		"pool_id": backendPoolID, "title": "Refactor bar module", "goal": "Split the large bar.go module",
		"priority": 95, "value": 4, "capabilities": []any{"testing"},
		"context_needs": []any{map[string]any{"artifact_id": barID, "necessity": "must", "operation": "read"}},
		"verification":  evidence,
	})
	docsTask := api.mustDo("POST", "/v1/tasks", map[string]any{
		"pool_id": backendPoolID, "title": "Refresh architecture doc", "goal": "Update architecture.md for retrying handler",
		"priority": 60, "value": 2, "capabilities": []any{"testing"},
		"context_needs": []any{map[string]any{"artifact_id": docsID, "necessity": "must", "operation": "read"}},
		"verification":  map[string]any{"mode": "external", "required_evidence": []any{}},
	})
	flaky := api.mustDo("POST", "/v1/tasks", map[string]any{
		"pool_id": backendPoolID, "title": "Fix flaky handler test", "goal": "Remove time-dependent assertion",
		"priority": 98, "value": 2.5, "capabilities": []any{"testing"},
		"context_needs": []any{map[string]any{"artifact_id": testID, "necessity": "must", "operation": "read"}},
		"verification":  evidence,
	})
	doomed := api.mustDo("POST", "/v1/tasks", map[string]any{
		"pool_id": backendPoolID, "title": "Integrate legacy importer", "goal": "Wire the old CSV importer",
		"priority": 97, "value": 1.5, "capabilities": []any{"testing"}, "max_failures": 1,
		"context_needs": []any{map[string]any{"artifact_id": testID, "necessity": "must", "operation": "read"}},
		"verification":  evidence,
	})
	// Data tasks.
	migrate := api.mustDo("POST", "/v1/tasks", map[string]any{
		"pool_id": dataPoolID, "title": "Migrate orders table", "goal": "Add tenant_id and indexes",
		"priority": 80, "value": 5, "capabilities": []any{"sql"}, "verification": evidence,
	})
	backfill := api.mustDo("POST", "/v1/tasks", map[string]any{
		"pool_id": dataPoolID, "title": "Backfill legacy rows", "goal": "Backfill tenant_id for old orders",
		"priority": 70, "value": 2, "capabilities": []any{"sql"}, "verification": evidence,
	})
	verifyData := api.mustDo("POST", "/v1/tasks", map[string]any{
		"pool_id": dataPoolID, "title": "Verify orders migration", "goal": "Check row counts after migration",
		"priority": 60, "value": 3, "capabilities": []any{"sql"}, "dependencies": []any{migrate["id"]},
		"verification": evidence,
	})
	_ = verifyData
	_ = cold
	_ = docsTask
	_ = flaky

	// Session A: backend agent with hot context for foo.go and stale docs v1.
	sessA := api.mustDo("POST", "/v1/sessions", map[string]any{
		"agent": map[string]any{
			"key": "backend-agent", "name": "backend-agent-1",
			"capabilities": []any{"repo:shop", "lang:go", "testing"},
			"provider":     "anthropic", "model": "claude-sonnet-demo",
		},
		"pool_ids": []any{backendPoolID}, "acl_subjects": []any{"team:backend"},
		"context_window_tokens": 100000, "reserved_output_tokens": 8000, "telemetry_mode": "snapshot",
		"budget": map[string]any{"limit_usd": 10, "hard_limit": true},
		"initial_manifest": map[string]any{
			"used_tokens": 2700,
			"entries": []any{
				map[string]any{
					"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
					"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.9},
				},
				map[string]any{
					"artifact_id": docsID, "version": "v1", "state": "in_context", "position": "history",
					"tokens": 900, "cache": map[string]any{"state": "warm", "confidence": 0.6},
				},
			},
		},
	})
	tokA := str(sessA["session_token"])
	sidA := nestedStr(sessA, "session", "id")
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "session", Detail: "backend-agent-1 starts with hot foo@v1 and stale docs@v1 in manifest", Status: "active"})
	_ = hot

	// Session B: data agent.
	sessB := api.mustDo("POST", "/v1/sessions", map[string]any{
		"agent": map[string]any{
			"key": "data-agent", "name": "data-agent-1", "capabilities": []any{"data:etl", "sql"},
			"provider": "anthropic", "model": "claude-haiku-demo",
		},
		"pool_ids": []any{dataPoolID}, "acl_subjects": []any{"team:data"},
		"context_window_tokens": 100000, "reserved_output_tokens": 8000, "telemetry_mode": "snapshot",
		"budget": map[string]any{"limit_usd": 10, "hard_limit": true},
	})
	tokB := str(sessB["session_token"])
	sidB := nestedStr(sessB, "session", "id")

	// Flow A.
	next := api.mustDo("POST", "/v1/sessions/"+sidA+"/next-task", map[string]any{"wait_seconds": 0, "request_id": "report-a-next-1"})
	leadTask := nestedStr(next, "task", "id")
	lease := asMap(next["lease"])
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "a:next-1", Detail: "hot context task wins over higher-priority cold task", Task: nestedStr(next, "task", "title"), Status: "leased"})
	api.mustDo("POST", "/v1/leases/"+str(lease["id"])+"/complete", map[string]any{
		"fencing_token": lease["fencing_token"], "summary": "Added table-driven tests for Foo",
		"verification": map[string]any{"checks": []any{map[string]any{"name": "go test ./...", "type": "tests", "status": "passed"}}},
		"usage":        map[string]any{"uncached_input_tokens": 1200, "cache_read_input_tokens": 48200, "cache_write_input_tokens": 2100, "output_tokens": 3400},
		"request_id":   "report-a-complete-1",
	})
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "a:complete-1", Detail: "evidence tests passed; usage recorded; foo.go manifest entries invalidated", Task: nestedStr(next, "task", "title"), Status: "done"})

	next2 := api.mustDo("POST", "/v1/sessions/"+sidA+"/next-task", map[string]any{"wait_seconds": 0, "request_id": "report-a-next-2"})
	lease2 := asMap(next2["lease"])
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "a:next-2", Detail: "must_refresh docs@v1 -> v2 beats fallback candidates", Task: nestedStr(next2, "task", "title"), Status: "leased"})
	complete2 := api.mustDo("POST", "/v1/leases/"+str(lease2["id"])+"/complete", map[string]any{
		"fencing_token": lease2["fencing_token"], "summary": "Rewrote architecture.md for retrying pipeline",
		"artifacts_touched": []any{map[string]any{"ref": "repo://shop/docs/architecture.md", "to_version": "v2", "change": "modified"}},
		"usage":             map[string]any{"uncached_input_tokens": 900, "cache_read_input_tokens": 12000, "output_tokens": 800},
		"request_id":        "report-a-complete-2",
	})
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "a:complete-2", Detail: "external verification mode -> lease submitted, task verification_pending", Task: nestedStr(next2, "task", "title"), Status: "verification_pending"})
	api.mustDo("POST", "/v1/tasks/"+str(complete2["task_id"])+"/verifications", map[string]any{
		"status": "passed", "summary": "Reviewed updated architecture doc", "evidence_refs": []any{"review://pr/42"},
	})
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "verify", Detail: "admin passes external verification -> task done", Task: nestedStr(next2, "task", "title"), Status: "done"})

	next3 := api.mustDo("POST", "/v1/sessions/"+sidA+"/next-task", map[string]any{"wait_seconds": 0, "request_id": "report-a-next-3"})
	lease3 := asMap(next3["lease"])
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "a:next-3", Detail: "no affinity left -> locality gate fallback picks priority", Task: nestedStr(next3, "task", "title"), Status: "leased"})
	api.mustDo("POST", "/v1/leases/"+str(lease3["id"])+"/fail", map[string]any{
		"fencing_token": lease3["fencing_token"], "failure_class": "mechanical",
		"summary": "handler test hit a 5ms timeout", "retry_requested": true,
	})
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "a:fail-1", Detail: "mechanical failure -> retry same session, failures=1", Task: nestedStr(next3, "task", "title"), Status: "ready"})

	next4 := api.mustDo("POST", "/v1/sessions/"+sidA+"/next-task", map[string]any{"wait_seconds": 0, "request_id": "report-a-next-4"})
	lease4 := asMap(next4["lease"])
	api.mustDo("POST", "/v1/leases/"+str(lease4["id"])+"/complete", map[string]any{
		"fencing_token": lease4["fencing_token"], "summary": "Replaced time assertion with deterministic fake clock",
		"verification": map[string]any{"checks": []any{map[string]any{"name": "go test ./...", "type": "tests", "status": "passed"}}},
		"usage":        map[string]any{"uncached_input_tokens": 1500, "cache_read_input_tokens": 20000, "cache_write_input_tokens": 300, "output_tokens": 1100},
		"request_id":   "report-a-complete-4",
	})
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "a:complete-4", Detail: "retry succeeded on attempt 2 (rework)", Task: nestedStr(next4, "task", "title"), Status: "done"})

	next5 := api.mustDo("POST", "/v1/sessions/"+sidA+"/next-task", map[string]any{"wait_seconds": 0, "request_id": "report-a-next-5"})
	lease5 := asMap(next5["lease"])
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "a:next-5", Detail: "next fallback candidate by priority", Task: nestedStr(next5, "task", "title"), Status: "leased"})
	fail5 := api.mustDo("POST", "/v1/leases/"+str(lease5["id"])+"/fail", map[string]any{
		"fencing_token": lease5["fencing_token"], "failure_class": "blocked_external",
		"summary": "legacy importer credentials are missing", "retry_requested": true,
	})
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "a:fail-5", Detail: "max_failures=1 reached -> task failed (MAX_FAILURES_REACHED)", Task: nestedStr(next5, "task", "title"), Status: str(fail5["task_status"])})

	// Flow B.
	nextB := api.mustDo("POST", "/v1/sessions/"+sidB+"/next-task", map[string]any{"wait_seconds": 0, "request_id": "report-b-next-1"})
	leaseB := asMap(nextB["lease"])
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "b:next-1", Detail: "only dependency-free ready task is leased", Task: nestedStr(nextB, "task", "title"), Status: "leased"})
	completeB := api.mustDo("POST", "/v1/leases/"+str(leaseB["id"])+"/complete", map[string]any{
		"fencing_token": leaseB["fencing_token"], "summary": "Applied SQL migration with tenant_id",
		"verification": map[string]any{"checks": []any{map[string]any{"name": "schema migration check", "type": "tests", "status": "passed"}}},
		"usage":        map[string]any{"uncached_input_tokens": 1500, "cache_read_input_tokens": 5000, "output_tokens": 1200},
		"request_id":   "report-b-complete-1",
	})
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "b:complete-1", Detail: "completion unblocks dependent task Verify orders migration", Task: nestedStr(nextB, "task", "title"), Status: "done"})
	_ = completeB
	api.mustDo("POST", "/v1/tasks/"+str(backfill["id"])+"/cancel", map[string]any{"reason": "Superseded by orders migration"})
	rep.Timeline = append(rep.Timeline, eventSummary{Step: "cancel", Detail: "Backfill task cancelled by admin", Task: str(backfill["title"]), Status: "cancelled"})
	api.try("POST", "/v1/sessions/"+sidB+"/peek-next", map[string]any{"max_candidates": 3})

	// Gather report data.
	poolsResp := api.mustDo("GET", "/v1/pools?limit=100", nil)
	poolName := map[string]string{}
	poolFairness := map[string]string{}
	for _, raw := range asSlice(poolsResp["items"]) {
		p := asMap(raw)
		id := str(p["id"])
		poolName[id] = str(p["name"])
		fg := "unassigned"
		if s, ok := p["fairness_group"].(string); ok && s != "" {
			fg = s
		}
		poolFairness[id] = fg
		rep.Pools = append(rep.Pools, poolSummary{
			ID: id, Name: str(p["name"]), Enabled: boolVal(p["enabled"]), FairnessGroup: strPtrOrNil(p["fairness_group"]),
			MaxActiveLeases: intVal(p["max_active_leases"]), QuotaWeight: num(p["quota_weight"]), TaskCounts: map[string]int{},
		})
	}
	sort.Slice(rep.Pools, func(i, j int) bool { return rep.Pools[i].Name < rep.Pools[j].Name })

	tasksResp := api.mustDo("GET", "/v1/tasks?limit=100", nil)
	titleByTask := map[string]string{}
	poolByTask := map[string]string{}
	valByTask := map[string]float64{}
	for _, raw := range asSlice(tasksResp["items"]) {
		t := asMap(raw)
		id := str(t["id"])
		titleByTask[id] = str(t["title"])
		poolByTask[id] = str(t["pool_id"])
		valByTask[id] = num(t["value"])
		ts := taskSummary{
			ID: id, PoolID: str(t["pool_id"]), PoolName: poolName[str(t["pool_id"])], Title: str(t["title"]),
			Status: str(t["status"]), Priority: intVal(t["priority"]), Value: num(t["value"]),
			AttemptsStarted: intVal(t["attempts_started"]), Failures: intVal(t["failures"]), Releases: intVal(t["releases"]),
			Verification: nestedStr(t, "verification", "mode"), ContextNeeds: len(asSlice(t["context_needs"])),
		}
		maxFailures := intVal(t["max_failures"])
		ts.FailuresLeft = maxFailures - ts.Failures
		if ts.FailuresLeft < 0 {
			ts.FailuresLeft = 0
		}
		rep.Tasks = append(rep.Tasks, ts)
	}
	sort.Slice(rep.Tasks, func(i, j int) bool {
		if rep.Tasks[i].PoolName != rep.Tasks[j].PoolName {
			return rep.Tasks[i].PoolName < rep.Tasks[j].PoolName
		}
		if rep.Tasks[i].Priority != rep.Tasks[j].Priority {
			return rep.Tasks[i].Priority > rep.Tasks[j].Priority
		}
		return rep.Tasks[i].Title < rep.Tasks[j].Title
	})
	for i := range rep.Pools {
		for _, t := range rep.Tasks {
			if t.PoolID == rep.Pools[i].ID {
				rep.Pools[i].TaskCounts[t.Status]++
			}
		}
	}

	// Decisions for both sessions.
	for _, s := range []struct {
		sid, label, token string
	}{{sidA, "backend-agent-1", tokA}, {sidB, "data-agent-1", tokB}} {
		resp := api.mustDo("GET", "/v1/sessions/"+s.sid+"/decisions?limit=100", nil)
		items := asSlice(resp["items"])
		// API returns newest first; present chronological order.
		for i := len(items) - 1; i >= 0; i-- {
			d := asMap(items[i])
			ds := decisionSummary{
				ID: str(d["id"]), SessionLabel: s.label, Result: str(d["result"]),
				SelectedTaskID: str(d["selected_task_id"]), SelectedTask: titleByTask[str(d["selected_task_id"])],
				Fallback: boolVal(d["fallback"]), ReasonCodes: stringSlice(d["reason_codes"]),
				ManifestRevision: intVal(d["manifest_revision"]), CreatedAt: str(d["created_at"]),
			}
			for _, craw := range asSlice(d["candidates"]) {
				c := asMap(craw)
				tid := str(c["task_id"])
				dc := decisionCandidate{
					TaskID: tid, TaskTitle: titleByTask[tid], PoolName: poolName[poolByTask[tid]],
					Rank: intVal(c["rank"]), Chosen: boolVal(c["chosen"]), Score: num(c["score"]),
					Fallback: boolVal(c["fallback"]), ReasonCodes: stringSlice(c["reason_codes"]),
				}
				if comp, ok := c["components"].(map[string]any); ok {
					dc.Components = comp
				}
				ds.Candidates = append(ds.Candidates, dc)
			}
			rep.Decisions = append(rep.Decisions, ds)
		}
	}

	now := time.Now().UTC()
	from := now.Add(-2 * time.Hour).Format(time.RFC3339)
	to := now.Add(2 * time.Hour).Format(time.RFC3339)
	q := url.Values{"from": {from}, "to": {to}}
	rep.Metrics = api.mustDo("GET", "/v1/metrics/summary?"+q.Encode(), nil)
	qPool := url.Values{"from": {from}, "to": {to}, "pool_id": {dataPoolID}}
	rep.MetricsByPool = api.mustDo("GET", "/v1/metrics/summary?"+qPool.Encode(), nil)
	// Attach pool names to task ids only used above; keep leadTask referenced.
	_ = leadTask
	_ = doomed
	_ = poolFairness
	_ = valByTask
	return rep
}

// ---------- JSON helpers ----------

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}
func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}
func nestedStr(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		cur = asMap(cur)[k]
	}
	s, _ := cur.(string)
	return s
}
func nestedNum(m map[string]any, keys ...string) float64 {
	var cur any = m
	for _, k := range keys {
		cur = asMap(cur)[k]
	}
	return num(cur)
}
func str(v any) string {
	s, _ := v.(string)
	return s
}
func strPtrOrNil(v any) *string {
	if s, ok := v.(string); ok && s != "" {
		return &s
	}
	return nil
}
func num(v any) float64 {
	f, _ := v.(float64)
	return f
}
func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}
func intVal(v any) int { return int(math.Round(num(v))) }
func stringSlice(v any) []string {
	out := []string{}
	for _, item := range asSlice(v) {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ---------- SVG chart helpers ----------

const (
	colBg     = "#f4f6fb"
	colCard   = "#ffffff"
	colInk    = "#172033"
	colMuted  = "#6b778c"
	colGrid   = "#e3e8f0"
	colBlue   = "#3b6cf6"
	colGreen  = "#1f9d6b"
	colAmber  = "#d98a12"
	colRed    = "#d9485f"
	colPurple = "#7b5be6"
	colTeal   = "#17879a"
	colPink   = "#c2478f"
)

func statusColor(status string) string {
	switch status {
	case "done":
		return colGreen
	case "failed":
		return colRed
	case "cancelled":
		return colMuted
	case "ready":
		return colBlue
	case "leased":
		return colPurple
	case "verification_pending":
		return colAmber
	case "blocked":
		return colTeal
	}
	return colMuted
}

func esc(s string) string { return html.EscapeString(s) }

func svgHeader(w, h int, title, subtitle string) *strings.Builder {
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" font-family="-apple-system, BlinkMacSystemFont, 'Segoe UI', Helvetica, Arial, sans-serif">`, w, h, w, h)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="%s"/>`, w, h, colBg)
	fmt.Fprintf(&b, `<text x="32" y="42" font-size="22" font-weight="700" fill="%s">%s</text>`, colInk, esc(title))
	fmt.Fprintf(&b, `<text x="32" y="66" font-size="13" fill="%s">%s</text>`, colMuted, esc(subtitle))
	return &b
}

func roundedBar(b *strings.Builder, x, y, w, h float64, fill string, rx float64) {
	if w < 0 {
		w = 0
	}
	fmt.Fprintf(b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s"/>`, x, y, w, h, rx, fill)
}

func pill(b *strings.Builder, x, y float64, label, fill string) {
	w := float64(len([]rune(label))*7 + 18)
	roundedBar(b, x, y-13, w, 20, fill, 10)
	fmt.Fprintf(b, `<text x="%.1f" y="%.1f" font-size="11" font-weight="600" fill="#ffffff">%s</text>`, x+9, y+1, esc(label))
}

func truncateLabel(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

func shortTaskID(id string) string {
	if len(id) > 13 {
		return id[:13]
	}
	return id
}

// Chart 1: tasks by status.
func chartTasksByStatus(rep *reportData) string {
	order := []string{"blocked", "ready", "leased", "verification_pending", "done", "failed", "cancelled"}
	counts := map[string]int{}
	for _, t := range rep.Tasks {
		counts[t.Status]++
	}
	w, h := 900, 430
	b := svgHeader(w, h, "Задачи в пулах по статусам", fmt.Sprintf("%d задач в %d пулах; снимок после сценария (workspace %s)", len(rep.Tasks), len(rep.Pools), rep.WorkspaceID))
	b.WriteString(`<rect x="24" y="84" width="852" height="322" rx="14" fill="` + colCard + `"/>`)
	maxCount := 1
	for _, s := range order {
		if counts[s] > maxCount {
			maxCount = counts[s]
		}
	}
	x0, barW := 170.0, 560.0
	for i, status := range order {
		y := 114.0 + float64(i)*40.0
		c := counts[status]
		fmt.Fprintf(b, `<text x="48" y="%.1f" font-size="13" fill="%s">%s</text>`, y+15, colInk, status)
		roundedBar(b, x0, y, barW, 22, colGrid, 6)
		if c > 0 {
			roundedBar(b, x0, y, barW*float64(c)/float64(maxCount), 22, statusColor(status), 6)
		}
		fmt.Fprintf(b, `<text x="%.1f" y="%.1f" font-size="13" font-weight="700" fill="%s">%d</text>`, x0+barW+14, y+16, colInk, c)
	}
	fmt.Fprintf(b, `<text x="48" y="418" font-size="11" fill="%s">Цвет = статус задачи. Готовые (ready) задачи ждут следующего next_task; done — завершены.</text>`, colMuted)
	b.WriteString(`</svg>`)
	return b.String()
}

// Chart 2: task board (what tasks were in each pool).
func chartPoolTasks(rep *reportData) string {
	rowH := 40
	headerH := 110
	legendH := 40
	w := 1280
	h := headerH + len(rep.Tasks)*rowH + legendH + 30
	b := svgHeader(w, h, "Какие задачи были в пулах", "Сортировка: пул → приоритет; длина синей полосы = priority (0–100), цвет статуса = текущее состояние")
	b.WriteString(`<rect x="24" y="84" width="1232" height="` + fmt.Sprint(h-112) + `" rx="14" fill="` + colCard + `"/>`)
	// Column headers.
	cols := []struct {
		x     float64
		label string
	}{
		{40, "Пул"}, {190, "Задача"}, {585, "Статус"}, {730, "Priority"}, {940, "Value"}, {1015, "Attempts"}, {1100, "Failures"}, {1185, "Needs"},
	}
	for _, c := range cols {
		fmt.Fprintf(b, `<text x="%.1f" y="106" font-size="11" font-weight="700" fill="%s" text-transform="uppercase">%s</text>`, c.x, colMuted, c.label)
	}
	for i, t := range rep.Tasks {
		y := 124.0 + float64(i)*float64(rowH)
		if i%2 == 1 {
			fmt.Fprintf(b, `<rect x="32" y="%.1f" width="1216" height="%d" fill="#f8faff"/>`, y-18, rowH)
		}
		poolColor := colBlue
		if t.PoolName == "data-pipeline" {
			poolColor = colTeal
		}
		roundedBar(b, 40, y-8, 6, 24, poolColor, 3)
		fmt.Fprintf(b, `<text x="54" y="%.1f" font-size="12" font-weight="600" fill="%s">%s</text>`, y+8, colInk, esc(t.PoolName))
		fmt.Fprintf(b, `<text x="190" y="%.1f" font-size="13" font-weight="600" fill="%s">%s</text>`, y+8, colInk, esc(truncateLabel(t.Title, 46)))
		fmt.Fprintf(b, `<text x="190" y="%.1f" font-size="10" fill="%s">%s · %s</text>`, y+22, colMuted, shortTaskID(t.ID), t.Verification)
		pill(b, 585, y+3, t.Status, statusColor(t.Status))
		roundedBar(b, 730, y-5, 180, 16, colGrid, 5)
		roundedBar(b, 730, y-5, 180*float64(t.Priority)/100.0, 16, statusColor(t.Status), 5)
		fmt.Fprintf(b, `<text x="918" y="%.1f" font-size="11" font-weight="600" fill="%s">%d</text>`, y+7, colMuted, t.Priority)
		fmt.Fprintf(b, `<text x="940" y="%.1f" font-size="12" fill="%s">%.1f</text>`, y+8, colInk, t.Value)
		fmt.Fprintf(b, `<text x="1015" y="%.1f" font-size="12" fill="%s">%d</text>`, y+8, colInk, t.AttemptsStarted)
		fmt.Fprintf(b, `<text x="1100" y="%.1f" font-size="12" fill="%s">%d (left %d)</text>`, y+8, colInk, t.Failures, t.FailuresLeft)
		fmt.Fprintf(b, `<text x="1185" y="%.1f" font-size="12" fill="%s">%d</text>`, y+8, colInk, t.ContextNeeds)
	}
	// Legend.
	ly := float64(h - 46)
	fmt.Fprintf(b, `<text x="40" y="%.1f" font-size="11" font-weight="700" fill="%s">Статусы:</text>`, ly, colMuted)
	x := 110.0
	for _, s := range []string{"ready", "verification_pending", "done", "failed", "cancelled"} {
		roundedBar(b, x, ly-11, 12, 12, statusColor(s), 3)
		fmt.Fprintf(b, `<text x="%.1f" y="%.1f" font-size="11" fill="%s">%s</text>`, x+18, ly, colInk, s)
		x += 42 + float64(len(s)*7)
	}
	b.WriteString(`</svg>`)
	return b.String()
}

// Chart 3: candidate scores per decision.
func chartDecisionCandidates(rep *reportData) string {
	decisions := rep.Decisions
	maxCandShown := 3
	blockH := 22 + maxCandShown*24 + 18
	rowH := 64 + blockH
	w := 1280
	h := 110 + len(decisions)*rowH + 50
	b := svgHeader(w, h, "Кандидаты и оценки в decision log", "Для каждого next_task/peek показаны топ-кандидаты: score, fallback и причины. Выбранный кандидат выделен тёмной рамкой/звездой.")
	maxScore := 1.0
	for _, d := range decisions {
		for _, c := range d.Candidates {
			if c.Score > maxScore {
				maxScore = c.Score
			}
		}
	}
	xBar0, barW := 450.0, 560.0
	for i, d := range decisions {
		y := 92.0 + float64(i)*float64(rowH)
		bgH := float64(blockH)
		b.WriteString(fmt.Sprintf(`<rect x="24" y="%.1f" width="1232" height="%.1f" rx="12" fill="%s"/>`, y, bgH, colCard))
		title := fmt.Sprintf("#%d  %s → %s", i+1, d.SessionLabel, d.Result)
		fmt.Fprintf(b, `<text x="42" y="%.1f" font-size="13" font-weight="700" fill="%s">%s</text>`, y+22, colInk, esc(title))
		if d.SelectedTask != "" {
			fmt.Fprintf(b, `<text x="42" y="%.1f" font-size="12" fill="%s">Выбрано: %s</text>`, y+40, colMuted, esc(d.SelectedTask))
		} else {
			fmt.Fprintf(b, `<text x="42" y="%.1f" font-size="12" fill="%s">Без выбора задачи</text>`, y+40, colMuted)
		}
		reasons := strings.Join(d.ReasonCodes, ", ")
		if len(reasons) > 68 {
			reasons = reasons[:67] + "…"
		}
		fmt.Fprintf(b, `<text x="42" y="%.1f" font-size="10" fill="%s">manifest_rev=%d · fallback=%v · %s</text>`, y+55, colMuted, d.ManifestRevision, d.Fallback, esc(reasons))
		for j, c := range d.Candidates {
			cy := y + 72 + float64(j)*24
			label := fmt.Sprintf("%s", truncateLabel(c.TaskTitle, 26))
			if c.Chosen {
				label = "★ " + label
			}
			fmt.Fprintf(b, `<text x="42" y="%.1f" font-size="11" fill="%s">%s</text>`, cy+11, colInk, esc(label))
			roundedBar(b, xBar0, cy, barW, 15, colGrid, 5)
			score := c.Score
			if score < 0 {
				score = 0
			}
			barLen := barW * score / maxScore
			if barLen < 2 && score > 0 {
				barLen = 2
			}
			fill := colBlue
			if c.Chosen {
				fill = colGreen
			} else if c.Fallback {
				fill = colAmber
			}
			roundedBar(b, xBar0, cy, barLen, 15, fill, 5)
			fallbackTag := ""
			if c.Fallback {
				fallbackTag = " (fallback)"
			}
			fmt.Fprintf(b, `<text x="%.1f" y="%.1f" font-size="11" font-weight="600" fill="%s">%.2f%s</text>`, xBar0+barW+10, cy+12, colInk, c.Score, fallbackTag)
		}
	}
	fmt.Fprintf(b, `<text x="42" y="%.1f" font-size="11" fill="%s">★ — выбранный кандидат. Зелёный = выбран, синий = обычный context-score, оранжевый = fallback (priority).</text>`, float64(h-24), colMuted)
	b.WriteString(`</svg>`)
	return b.String()
}

// Chart 4: score components of the first decision (hot vs cold).
func chartScoreBreakdown(rep *reportData) string {
	var first *decisionSummary
	for i := range rep.Decisions {
		if len(rep.Decisions[i].Candidates) > 0 && rep.Decisions[i].SessionLabel == "backend-agent-1" {
			first = &rep.Decisions[i]
			break
		}
	}
	w, h := 1240, 520
	title := "Почему выбрана hot-задача: компоненты скоринга"
	sub := "Первый next_task сессии backend-agent-1: сравнение выбранной задачи с альтернативами (locality подняла affinity)"
	b := svgHeader(w, h, title, sub)
	b.WriteString(`<rect x="24" y="84" width="1192" height="412" rx="14" fill="` + colCard + `"/>`)
	if first == nil {
		b.WriteString(`<text x="48" y="130" font-size="14" fill="` + colMuted + `">Нет данных о решениях</text></svg>`)
		return b.String()
	}
	// Table header.
	cols := []struct {
		x     float64
		label string
	}{
		{46, "Задача"}, {300, "Score"}, {390, "Выбор"}, {470, "p_success"}, {560, "value"},
		{650, "cost_add"}, {750, "cost_carry"}, {850, "cost_compute"}, {960, "cost_rework"}, {1070, "risk_penalty"},
	}
	for _, c := range cols {
		fmt.Fprintf(b, `<text x="%.1f" y="116" font-size="11" font-weight="700" fill="%s">%s</text>`, c.x, colMuted, c.label)
	}
	for i, c := range first.Candidates {
		y := 142.0 + float64(i)*46
		if i%2 == 1 {
			fmt.Fprintf(b, `<rect x="32" y="%.1f" width="1176" height="40" fill="#f8faff"/>`, y-22)
		}
		star := ""
		if c.Chosen {
			star = "★ "
		}
		fmt.Fprintf(b, `<text x="46" y="%.1f" font-size="12" font-weight="600" fill="%s">%s%s</text>`, y+2, colInk, star, esc(truncateLabel(c.TaskTitle, 34)))
		fmt.Fprintf(b, `<text x="46" y="%.1f" font-size="10" fill="%s">%s · fallback=%v</text>`, y+17, colMuted, shortTaskID(c.TaskID), c.Fallback)
		fmt.Fprintf(b, `<text x="300" y="%.1f" font-size="13" font-weight="700" fill="%s">%.4f</text>`, y+4, colInk, c.Score)
		choice := "—"
		choiceColor := colMuted
		if c.Chosen {
			choice = "chosen"
			choiceColor = colGreen
		}
		fmt.Fprintf(b, `<text x="390" y="%.1f" font-size="11" font-weight="700" fill="%s">%s</text>`, y+4, choiceColor, choice)
		comp := c.Components
		if comp == nil {
			fmt.Fprintf(b, `<text x="470" y="%.1f" font-size="11" fill="%s">fallback: только priority + aging</text>`, y+4, colMuted)
		} else {
			fmt.Fprintf(b, `<text x="470" y="%.1f" font-size="11" fill="%s">%.3f</text>`, y+4, colInk, num(comp["p_success"]))
			fmt.Fprintf(b, `<text x="560" y="%.1f" font-size="11" fill="%s">%.3f</text>`, y+4, colInk, num(comp["value"]))
			fmt.Fprintf(b, `<text x="650" y="%.1f" font-size="11" fill="%s">%.6f</text>`, y+4, colInk, num(comp["cost_add_usd"]))
			fmt.Fprintf(b, `<text x="750" y="%.1f" font-size="11" fill="%s">%.6f</text>`, y+4, colInk, num(comp["cost_carry_usd"]))
			fmt.Fprintf(b, `<text x="850" y="%.1f" font-size="11" fill="%s">%.6f</text>`, y+4, colInk, num(comp["cost_compute_usd"]))
			fmt.Fprintf(b, `<text x="960" y="%.1f" font-size="11" fill="%s">%.6f</text>`, y+4, colInk, num(comp["cost_rework_usd"]))
			fmt.Fprintf(b, `<text x="1070" y="%.1f" font-size="11" fill="%s">%.6f</text>`, y+4, colInk, num(comp["risk_penalty_usd"]))
		}
	}
	// Horizontal explanation bars for score share.
	baseY := 330.0
	fmt.Fprintf(b, `<text x="46" y="%.1f" font-size="12" font-weight="700" fill="%s">Вклад в решение (score, относительная шкала)</text>`, baseY, colInk)
	maxScore := 1.0
	for _, c := range first.Candidates {
		if c.Score > maxScore {
			maxScore = c.Score
		}
	}
	for i, c := range first.Candidates {
		y := baseY + 22 + float64(i)*28
		barX, barMax := 320.0, 660.0
		fmt.Fprintf(b, `<text x="46" y="%.1f" font-size="11" fill="%s">%s</text>`, y+12, colInk, esc(truncateLabel(c.TaskTitle, 36)))
		roundedBar(b, barX, y, barMax, 18, colGrid, 6)
		fill := colBlue
		if c.Chosen {
			fill = colGreen
		} else if c.Fallback {
			fill = colAmber
		}
		roundedBar(b, barX, y, barMax*c.Score/maxScore, 18, fill, 6)
		fmt.Fprintf(b, `<text x="%.1f" y="%.1f" font-size="11" font-weight="700" fill="%s">%.2f</text>`, barX+barMax+12, y+13, colInk, c.Score)
	}
	// Reason codes strip at bottom.
	reasons := strings.Join(first.Candidates[0].ReasonCodes, " · ")
	fmt.Fprintf(b, `<text x="46" y="%.1f" font-size="11" fill="%s">Причины выбранного кандидата: %s</text>`, float64(h-42), colMuted, esc(reasons))
	b.WriteString(`</svg>`)
	return b.String()
}

// Chart 5: metrics dashboard.
func chartMetricsDashboard(rep *reportData) string {
	w, h := 1240, 560
	b := svgHeader(w, h, "Метрики после сценария", "GET /v1/metrics/summary по завершённым (done) и проваленным (failed) задачам; CVT = cost per verified task")
	m := rep.Metrics
	// KPI cards.
	cards := []struct {
		label string
		value string
		sub   string
		color string
	}{
		{"verified_tasks", fmt.Sprintf("%.0f", num(m["verified_tasks"])), "done tasks", colGreen},
		{"cost_per_verified_task", fmt.Sprintf("$%.5f", num(m["cost_per_verified_task_usd"])), fmt.Sprintf("total $%.5f", num(m["total_cost_usd"])), colBlue},
		{"pass_rate", fmt.Sprintf("%.1f%%", num(m["pass_rate"])*100), "done / (done+failed)", colPurple},
		{"rework_rate", fmt.Sprintf("%.1f%%", num(m["rework_rate"])*100), "attempts_started > 1", colAmber},
		{"p95_wait_seconds", fmt.Sprintf("%.3fs", num(m["p95_wait_seconds"])), "lease wait_ms p95", colTeal},
		{"tokens_per_verified_task", fmt.Sprintf("%.0f", num(m["tokens_per_verified_task"])), "all token categories", colPink},
	}
	cardW := 190.0
	for i, c := range cards {
		x := 32.0 + float64(i)*(cardW+8)
		roundedBar(b, x, 88, cardW, 104, colCard, 12)
		roundedBar(b, x, 88, 6, 104, c.color, 3)
		fmt.Fprintf(b, `<text x="%.1f" y="112" font-size="10" font-weight="700" fill="%s">%s</text>`, x+18, colMuted, c.label)
		fmt.Fprintf(b, `<text x="%.1f" y="148" font-size="23" font-weight="800" fill="%s">%s</text>`, x+18, colInk, c.value)
		fmt.Fprintf(b, `<text x="%.1f" y="171" font-size="10" fill="%s">%s</text>`, x+18, colMuted, c.sub)
	}
	// Tokens breakdown.
	y0 := 230.0
	roundedBar(b, 32, y0, 580, 292, colCard, 14)
	fmt.Fprintf(b, `<text x="52" y="%.1f" font-size="14" font-weight="700" fill="%s">Токены по категориям</text>`, y0+30, colInk)
	tokens := asMap(m["tokens"])
	cats := []struct {
		key, label, color string
	}{
		{"uncached_input", "uncached input", colBlue},
		{"cache_read", "cache read", colGreen},
		{"cache_write", "cache write", colAmber},
		{"output", "output", colPurple},
	}
	maxTok := 1.0
	for _, c := range cats {
		if v := num(tokens[c.key]); v > maxTok {
			maxTok = v
		}
	}
	for i, c := range cats {
		y := y0 + 58 + float64(i)*52
		v := num(tokens[c.key])
		fmt.Fprintf(b, `<text x="52" y="%.1f" font-size="12" fill="%s">%s</text>`, y+13, colInk, c.label)
		roundedBar(b, 190, y, 330, 20, colGrid, 6)
		roundedBar(b, 190, y, 330*v/maxTok, 20, c.color, 6)
		fmt.Fprintf(b, `<text x="532" y="%.1f" font-size="12" font-weight="700" fill="%s">%.0f</text>`, y+14, colInk, v)
	}
	fmt.Fprintf(b, `<text x="52" y="%.1f" font-size="11" fill="%s">rework_rate = доля done-задач с attempts_started &gt; 1. p95 ожидания берётся из leases.wait_ms.</text>`, y0+276, colMuted)

	// Assurance & fairness.
	roundedBar(b, 632, y0, 576, 292, colCard, 14)
	fmt.Fprintf(b, `<text x="652" y="%.1f" font-size="14" font-weight="700" fill="%s">По уровню верификации</text>`, y0+30, colInk)
	byAssurance := asSlice(m["by_assurance"])
	for i, raw := range byAssurance {
		g := asMap(raw)
		y := y0 + 52 + float64(i)*42
		label := fmt.Sprintf("%s · %d задач · $%v/task", str(g["assurance"]), intVal(g["verified_tasks"]), g["cost_per_verified_task_usd"])
		fmt.Fprintf(b, `<text x="652" y="%.1f" font-size="12" fill="%s">%s</text>`, y+14, colInk, esc(label))
	}
	fy := y0 + 52 + float64(len(byAssurance))*42 + 22
	fmt.Fprintf(b, `<text x="652" y="%.1f" font-size="14" font-weight="700" fill="%s">Fairness groups</text>`, fy, colInk)
	groups := asSlice(m["fairness_groups"])
	for i, raw := range groups {
		g := asMap(raw)
		y := fy + 22 + float64(i)*34
		label := fmt.Sprintf("%s · %d задач · p95 wait %vs", str(g["fairness_group"]), intVal(g["verified_tasks"]), g["p95_wait_seconds"])
		fmt.Fprintf(b, `<text x="652" y="%.1f" font-size="12" fill="%s">%s</text>`, y+12, colInk, esc(label))
	}
	// Costs note.
	fmt.Fprintf(b, `<text x="652" y="%.1f" font-size="11" fill="%s">stale_context_incidents=%v · conflict_incidents=%v</text>`, float64(h-26), colMuted, m["stale_context_incidents"], m["conflict_incidents"])
	b.WriteString(`</svg>`)
	return b.String()
}

// HTML gallery referencing the SVG files.
func indexHTML(rep *reportData) string {
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="ru"><head><meta charset="utf-8"><title>Context Broker Go — отчёт</title>
<style>body{margin:0;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;background:#eef1f7;color:#172033}main{max-width:1320px;margin:0 auto;padding:32px}h1{margin:0 0 6px}p.meta{color:#6b778c;margin:0 0 24px}section{background:#fff;border-radius:16px;padding:20px 20px 12px;margin:0 0 22px;box-shadow:0 2px 12px rgba(20,30,60,.06)}section h2{margin:0 0 10px;font-size:18px}section p{margin:0 0 12px;color:#52607a;font-size:13px;line-height:1.5}img{width:100%;height:auto;display:block;border-radius:10px}code{background:#eef1f7;padding:1px 5px;border-radius:5px}a{color:#3b6cf6}table{border-collapse:collapse;width:100%;font-size:13px}td,th{padding:7px 10px;border-bottom:1px solid #e3e8f0;text-align:left}th{color:#6b778c;font-size:11px;text-transform:uppercase}.pill{padding:2px 8px;border-radius:999px;color:#fff;font-size:11px;font-weight:600}</style></head><body><main>`)
	fmt.Fprintf(&b, `<h1>Context Broker (Go) — результаты сценария</h1><p class="meta">Сгенерировано %s · workspace <code>%s</code> · <a href="report.json">report.json</a> · <a href="test-summary.md">test-summary.md</a></p>`, esc(rep.GeneratedAt), esc(rep.WorkspaceID))
	b.WriteString(`<section><h2>1. Задачи по статусам</h2><p>Сколько задач в пулах находится в каждом статусе после сценария. <code>done</code> — успешно завершённые, <code>ready</code> — ждут следующего <code>next_task</code>.</p><img src="charts/tasks_by_status.svg" alt="tasks by status"></section>`)
	b.WriteString(`<section><h2>2. Задачи в пулах</h2><p>Все задачи сценария: пул, приоритет (0–100), ценность, число попыток, ошибки и пересечение с контекстом. Видно, почему hot-задача (priority 55) выиграла у cold-задачи (priority 95), а fallback-задачи выбирались по приоритету.</p><img src="charts/pool_tasks.svg" alt="pool tasks"></section>`)
	b.WriteString(`<section><h2>3. Кандидаты и причины выбора</h2><p>Каждое решение планировщика из <code>decision log</code>: топ-3 кандидата, score, fallback и reason codes. ★ — выбранная задача.</p><img src="charts/decision_candidates.svg" alt="decision candidates"></section>`)
	b.WriteString(`<section><h2>4. Разбор скоринга первого решения</h2><p>Компоненты scoring v0 для выбранной hot-задачи и альтернатив: <code>value</code>, <code>p_success</code>, <code>cost_add</code>, <code>cost_carry</code>, <code>cost_compute</code>, <code>cost_rework</code>, <code>risk_penalty</code>. У cold-задачи 20000 токенов контекста, поэтому <code>cost_add</code> резко выше.</p><img src="charts/score_breakdown.svg" alt="score breakdown"></section>`)
	b.WriteString(`<section><h2>5. Метрики</h2><p>Сводка <code>GET /v1/metrics/summary</code>: CVT, pass rate, rework rate, p95 ожидания, токены и разбивка по assurance/fairness.</p><img src="charts/metrics_dashboard.svg" alt="metrics"></section>`)
	b.WriteString(`<section><h2>Хронология сценария</h2><table><tr><th>Шаг</th><th>Что произошло</th><th>Задача</th><th>Статус</th></tr>`)
	for _, e := range rep.Timeline {
		fmt.Fprintf(&b, `<tr><td><code>%s</code></td><td>%s</td><td>%s</td><td><span class="pill" style="background:%s">%s</span></td></tr>`, esc(e.Step), esc(e.Detail), esc(e.Task), statusColor(e.Status), esc(e.Status))
	}
	b.WriteString(`</table></section></main></body></html>`)
	return b.String()
}

var dbNameRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// ensureDatabase creates the report database when it does not exist yet so
// `make report` works on a fresh Postgres instance.
func ensureDatabase(ctx context.Context, databaseURL string) error {
	u, err := url.Parse(databaseURL)
	if err != nil {
		return err
	}
	name := strings.TrimPrefix(u.Path, "/")
	if !dbNameRe.MatchString(name) {
		return fmt.Errorf("invalid database name %q", name)
	}
	adminURL := *u
	adminURL.Path = "/postgres"
	admin, err := pgxpool.New(ctx, adminURL.String())
	if err != nil {
		return err
	}
	defer admin.Close()
	var exists bool
	if err := admin.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname=$1)", name).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
			return err
		}
	}
	return nil
}
