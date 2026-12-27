package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/context-broker/context-broker/internal/httpapi"
)

// TestStandaloneMCPHandlerAndSessionServer verifies the two transports used by
// cmd/cb-mcp: the standalone Streamable HTTP handler (mounted at /v1/mcp and
// /mcp) and an MCP server scoped to a session token for stdio clients.
func TestStandaloneMCPHandlerAndSessionServer(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	fooID := getStr(getMap(foo["artifact"])["id"])
	pool := api.pool(nil)
	task := api.task(getStr(pool["id"]), map[string]any{
		"title": "Standalone MCP task", "priority": 50,
		"context_needs": []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}},
	})
	token, _, _ := api.session([]string{getStr(pool["id"])}, map[string]any{
		"initial_manifest": map[string]any{
			"used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	})

	mcpApp := &httpapi.App{Svc: testSvc, Cfg: testCfg}
	standalone := httptest.NewServer(mcpApp.MCPHandler())
	defer standalone.Close()

	// HTTP auth rules are identical to the combined server.
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	for _, tc := range []struct {
		name  string
		token string
		want  int
	}{
		{"missing token", "", 401},
		{"admin token rejected", testAdmin, 403},
	} {
		req, _ := http.NewRequest("POST", standalone.URL+"/v1/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Fatalf("%s: status=%d, want %d", tc.name, res.StatusCode, tc.want)
		}
	}

	// Both mount points work for a real MCP client.
	for _, path := range []string{"/v1/mcp", "/mcp"} {
		client := connectMCPURL(t, standalone.URL+path, token)
		tools, err := client.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatalf("list tools %s: %v", path, err)
		}
		if len(tools.Tools) != 8 {
			t.Fatalf("tools at %s = %d, want 8", path, len(tools.Tools))
		}
		_, peek := mcpCall(t, client, "peek_next", map[string]any{"max_candidates": 1})
		if getStr(peek["result"]) != "preview" {
			t.Fatalf("peek at %s = %v", path, peek)
		}
		cands := getSlice(peek["candidates"])
		if len(cands) != 1 || getStr(getMap(getMap(cands[0])["task"])["id"]) != getStr(task["id"]) {
			t.Fatalf("peek candidates at %s = %v", path, cands)
		}
	}

	// The stdio path builds an MCP server directly from a session token; an
	// in-memory transport exercises the same server without child processes.
	ctx := context.Background()
	stdioServer, err := mcpApp.NewMCPServerForToken(ctx, token)
	if err != nil {
		t.Fatalf("NewMCPServerForToken: %v", err)
	}
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := stdioServer.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "stdio-test", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 8 {
		t.Fatalf("stdio tools=%v err=%v", tools, err)
	}
	next, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "next_task", Arguments: map[string]any{
		"wait_seconds": 0, "request_id": "standalone-stdio-next-1",
	}})
	if err != nil || next.IsError {
		t.Fatalf("stdio next_task err=%v result=%v", err, next)
	}
	if getStr(getMap(next.StructuredContent)["result"]) != "task" ||
		getStr(nestedTestStr(next.StructuredContent, "task", "id")) != getStr(task["id"]) {
		t.Fatalf("stdio next_task = %v", next.StructuredContent)
	}

	if _, err := mcpApp.NewMCPServerForToken(ctx, testAdmin); err == nil {
		t.Fatal("admin token must not be accepted for MCP server")
	}
	if _, err := mcpApp.NewMCPServerForToken(ctx, "cb_sess_invalid"); err == nil {
		t.Fatal("invalid session token must not be accepted for MCP server")
	}
}

func nestedTestStr(v any, keys ...string) string {
	cur := v
	for _, k := range keys {
		cur = getMap(cur)[k]
	}
	s, _ := cur.(string)
	return s
}
