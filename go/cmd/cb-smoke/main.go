package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/context-broker/context-broker/internal/config"
	"github.com/context-broker/context-broker/internal/db"
	"github.com/context-broker/context-broker/internal/httpapi"
	"github.com/context-broker/context-broker/internal/service"
)

// cb-smoke boots an in-process server on a random port, seeds data via REST,
// then drives the MCP Streamable HTTP endpoint with a real MCP client.
// It uses an isolated workspace id so repeated runs do not collide.
func main() {
	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		fail("config", err)
	}
	cfg.WorkspaceID = fmt.Sprintf("ws_smoke_%d", time.Now().UnixNano())

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		fail("database", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		fail("migrate", err)
	}
	svc := service.New(pool, cfg, nil)
	defer svc.Close()
	server := httptest.NewServer((&httpapi.App{Svc: svc, Cfg: cfg}).Handler())
	defer server.Close()
	// The MCP client below talks to the standalone MCP handler (the same one
	// cmd/cb-mcp serves), proving it works without the REST router around it.
	mcpOnly := httptest.NewServer((&httpapi.App{Svc: svc, Cfg: cfg}).MCPHandler())
	defer mcpOnly.Close()
	api := &restClient{base: server.URL, token: cfg.AdminToken}

	// 1. Control plane: register artifacts, pool, tasks and a session via REST.
	foo := api.must("POST", "/v1/artifacts/versions", map[string]any{
		"ref": "repo://smoke/foo.go", "kind": "file", "version": "v1", "size_tokens": 1840,
		"content": "package smoke\nfunc Foo() int { return 42 }\n", "content_type": "text/plain",
		"acl": []any{"team:smoke"}, "trust": "source_code",
	})
	test := api.must("POST", "/v1/artifacts/versions", map[string]any{
		"ref": "repo://smoke/foo_test.go", "kind": "file", "version": "v1", "size_tokens": 2100,
		"content": "package smoke\n// placeholder test\n", "content_type": "text/plain",
		"acl": []any{"team:smoke"}, "trust": "source_code",
	})
	poolBody := api.must("POST", "/v1/pools", map[string]any{
		"name": "smoke-pool", "allowed_capabilities": []any{"repo:smoke", "lang:go"},
		"allowed_models": []any{"anthropic/*"}, "max_active_leases": 4, "per_session_max_leases": 1,
		"lease_ttl_seconds": 60, "lease_max_seconds": 120, "default_max_failures": 3, "max_releases_per_task": 3,
	})
	poolID := str(poolBody["id"])
	fooID := str(attr(foo, "artifact", "id"))
	testID := str(attr(test, "artifact", "id"))
	api.must("POST", "/v1/tasks", map[string]any{
		"pool_id": poolID, "title": "Cold unrelated task", "priority": 95, "value": 4,
		"capabilities":  []any{"testing"},
		"context_needs": []any{map[string]any{"artifact_id": testID, "necessity": "must", "operation": "read"}},
	})
	hot := api.must("POST", "/v1/tasks", map[string]any{
		"pool_id": poolID, "title": "Hot foo tests", "goal": "Cover foo.go with tests", "priority": 55, "value": 3,
		"capabilities": []any{"testing"}, "acceptance_criteria": []any{"go test ./... passes"},
		"verification": map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
		"context_needs": []any{
			map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"},
			map[string]any{"artifact_id": testID, "necessity": "must", "operation": "edit"},
		},
	})
	hotID := str(hot["id"])
	created := api.must("POST", "/v1/sessions", map[string]any{
		"agent": map[string]any{
			"key": "smoke-agent", "name": "smoke-agent-1", "capabilities": []any{"repo:smoke", "lang:go", "testing"},
			"provider": "anthropic", "model": "claude-smoke",
		},
		"pool_ids": []any{poolID}, "acl_subjects": []any{"team:smoke"},
		"context_window_tokens": 100000, "reserved_output_tokens": 8000, "telemetry_mode": "snapshot",
		"budget": map[string]any{"limit_usd": 10, "hard_limit": true},
		"initial_manifest": map[string]any{
			"used_tokens": 1840,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1840, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	})
	token := str(created["session_token"])
	sid := str(attr(created, "session", "id"))

	// 2. Runtime via MCP Streamable HTTP as a real client.
	client := mcp.NewClient(&mcp.Implementation{Name: "cb-smoke", Version: "0.1.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             mcpOnly.URL + "/v1/mcp",
		HTTPClient:           &http.Client{Transport: &bearerRoundTripper{token: token, base: http.DefaultTransport}},
		DisableStandaloneSSE: true,
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		fail("mcp connect", err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		fail("mcp tools/list", err)
	}
	if len(tools.Tools) != 8 {
		fail("mcp tools/list", fmt.Errorf("got %d tools, want 8", len(tools.Tools)))
	}
	peek, err := callTool(ctx, session, "peek_next", map[string]any{"max_candidates": 2})
	if err != nil || peek.IsError {
		fail("mcp peek_next", fmt.Errorf("err=%v result=%v", err, peek))
	}
	next, err := callTool(ctx, session, "next_task", map[string]any{"wait_seconds": 0, "request_id": "smoke-next-1"})
	if err != nil || next.IsError {
		fail("mcp next_task", fmt.Errorf("err=%v result=%v", err, next))
	}
	nextData := asMap(next.StructuredContent)
	if str(attr(nextData, "task", "id")) != hotID {
		fail("mcp next_task", fmt.Errorf("chose %v, want hot task %s", attr(nextData, "task", "id"), hotID))
	}
	lease := asMap(nextData["lease"])
	leaseID := str(lease["id"])
	leaseFence := lease["fencing_token"]
	text := firstText(next)
	if !strings.Contains(text, "Already in context") || !strings.Contains(text, "Must read") {
		fail("mcp next_task text", fmt.Errorf("unexpected compact text: %q", text))
	}
	replay, err := callTool(ctx, session, "next_task", map[string]any{"wait_seconds": 0, "request_id": "smoke-next-1"})
	if err != nil || replay.IsError || str(attr(asMap(replay.StructuredContent), "lease", "id")) != leaseID {
		fail("mcp next_task replay", fmt.Errorf("err=%v result=%v", err, replay))
	}
	contextRes, err := callTool(ctx, session, "get_context", map[string]any{"artifact_id": testID, "mode": "full", "max_tokens": 200})
	if err != nil || contextRes.IsError || !strings.Contains(str(asMap(contextRes.StructuredContent)["content"]), "package smoke") {
		fail("mcp get_context", fmt.Errorf("err=%v result=%v", err, contextRes))
	}
	complete, err := callTool(ctx, session, "complete_task", map[string]any{
		"lease_id": leaseID, "fencing_token": leaseFence, "summary": "smoke tests added",
		"verification": map[string]any{"checks": []any{
			map[string]any{"name": "go test ./...", "type": "tests", "status": "passed"},
		}},
		"usage":      map[string]any{"uncached_input_tokens": 1000, "cache_read_input_tokens": 4000, "output_tokens": 600},
		"request_id": "smoke-complete-1",
	})
	if err != nil || complete.IsError || str(asMap(complete.StructuredContent)["task_status"]) != "done" {
		fail("mcp complete_task", fmt.Errorf("err=%v result=%v", err, complete))
	}

	summary := map[string]any{
		"ok": true, "workspace_id": cfg.WorkspaceID, "session_id": sid, "pool_id": poolID, "mcp_transport": "standalone Streamable HTTP",
		"chosen_task_id": hotID, "lease_id": leaseID, "tools": len(tools.Tools),
		"reason_codes": asMap(nextData)["reason_codes"], "complete": complete.StructuredContent,
	}
	b, _ := json.MarshalIndent(summary, "", "  ")
	slog.Info("smoke passed", "result", string(b))
	fmt.Println(string(b))
}

type bearerRoundTripper struct {
	token string
	base  http.RoundTripper
}

func (t *bearerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(clone)
}

type restClient struct {
	base  string
	token string
}

func (c *restClient) must(method, path string, body any) map[string]any {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, c.base+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		fail(method+" "+path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		fail(method+" "+path, fmt.Errorf("status=%d body=%s", res.StatusCode, string(raw)))
	}
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return out
}

func callTool(ctx context.Context, s *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, error) {
	return s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
}

func firstText(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func attr(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		cur = asMap(cur)[k]
	}
	return cur
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func fail(step string, err error) {
	slog.Error("smoke failed", "step", step, "error", err)
	os.Exit(1)
}
