package httpapi_test

import (
	"context"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(clone)
}

func connectMCP(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	return connectMCPURL(t, testServer.URL+"/v1/mcp", token)
}

func connectMCPURL(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "context-broker-test", Version: "0.1.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           &http.Client{Transport: &bearerTransport{token: token, base: http.DefaultTransport}},
		DisableStandaloneSSE: true,
	}
	session, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("connect mcp: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func mcpCall(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, map[string]any) {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	data := getMap(res.StructuredContent)
	return res, data
}

func mcpText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestMCPToolsetAndFullWorkflow(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{
		"size_tokens": 1840, "content": "package shop\nfunc Foo() error { return nil }\n",
	})
	test := api.artifact("repo://shop/foo_test.go", "v1", map[string]any{
		"size_tokens": 2100, "content": "package shop\n// test placeholder\n",
	})
	secret := api.artifact("repo://shop/secret.go", "v1", map[string]any{
		"size_tokens": 100, "content": "TOP SECRET", "acl": []any{"team:other"},
	})
	fooID := getStr(getMap(foo["artifact"])["id"])
	testID := getStr(getMap(test["artifact"])["id"])
	secretID := getStr(getMap(secret["artifact"])["id"])
	pool := api.pool(nil)
	cold := api.task(getStr(pool["id"]), map[string]any{
		"title": "Cold task", "priority": 90, "value": 4,
		"context_needs": []any{map[string]any{"artifact_id": testID, "necessity": "must", "operation": "read"}},
	})
	hot := api.task(getStr(pool["id"]), map[string]any{
		"title": "Hot foo tests", "goal": "Cover foo.go with tests", "priority": 55, "value": 3,
		"acceptance_criteria": []any{"go test ./... passes"},
		"context_needs": []any{
			map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"},
			map[string]any{"artifact_id": testID, "necessity": "must", "operation": "edit"},
		},
	})
	token, sid, _ := api.session([]string{getStr(pool["id"])}, map[string]any{
		"initial_manifest": map[string]any{
			"used_tokens": 1840,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1840, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	})
	client := connectMCP(t, token)

	tools, err := client.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	names := make([]string, 0, len(tools.Tools))
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	wantNames := []string{"complete_task", "fail_task", "get_context", "next_task", "peek_next", "release_task", "renew_lease", "report_usage"}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("tools=%v want=%v", names, wantNames)
	}

	peekRes, peekData := mcpCall(t, client, "peek_next", map[string]any{"max_candidates": 2})
	if peekRes.IsError || getStr(peekData["result"]) != "preview" {
		t.Fatalf("peek=%v %v", peekRes.IsError, peekData)
	}
	peekCands := getSlice(peekData["candidates"])
	if len(peekCands) == 0 || getStr(getMap(getMap(peekCands[0])["task"])["id"]) != getStr(hot["id"]) ||
		getNum(getMap(peekCands[0])["estimated_new_context_tokens"]) != 2100 {
		t.Fatalf("peek candidates=%v", peekCands)
	}

	nextArgs := map[string]any{"wait_seconds": 0, "request_id": "mcp-next-1"}
	nextRes, nextData := mcpCall(t, client, "next_task", nextArgs)
	if nextRes.IsError || getStr(nextData["result"]) != "task" {
		t.Fatalf("next=%v %v", nextRes.IsError, nextData)
	}
	if getStr(getMap(nextData["task"])["id"]) != getStr(hot["id"]) || getStr(getMap(nextData["task"])["id"]) == getStr(cold["id"]) {
		t.Fatalf("chose task=%v", nextData["task"])
	}
	delta := getMap(nextData["context_delta"])
	if getStr(getMap(getSlice(delta["already_available"])[0])["artifact_id"]) != fooID ||
		getStr(getMap(getSlice(delta["must_read"])[0])["artifact_id"]) != testID {
		t.Fatalf("delta=%v", delta)
	}
	reasons := asStringSlice(nextData["reason_codes"])
	if !containsStrSlice(reasons, "AFFINITY_HOT") || !containsStrSlice(reasons, "LOW_DELTA") {
		t.Fatalf("reasons=%v", reasons)
	}
	text := mcpText(nextRes)
	if !strings.Contains(text, "Already in context") || !strings.Contains(text, "Must read") {
		t.Fatalf("next_task text=%q", text)
	}

	replayRes, replayData := mcpCall(t, client, "next_task", nextArgs)
	if replayRes.IsError || !reflect.DeepEqual(replayData, nextData) {
		t.Fatalf("replay mismatch:\n%v\n%v", replayData, nextData)
	}

	ctxRes, ctxData := mcpCall(t, client, "get_context", map[string]any{"artifact_id": testID, "mode": "full", "max_tokens": 200})
	if ctxRes.IsError || !strings.Contains(getStr(ctxData["content"]), "package shop") || getStr(ctxData["trust"]) != "source_code" {
		t.Fatalf("get_context=%v %v", ctxRes.IsError, ctxData)
	}
	if !strings.Contains(mcpText(ctxRes), "package shop") {
		t.Fatalf("get_context text=%q", mcpText(ctxRes))
	}

	deniedRes, deniedData := mcpCall(t, client, "get_context", map[string]any{"artifact_id": secretID, "mode": "full"})
	if !deniedRes.IsError || getStr(getMap(deniedData["error"])["code"]) != "NOT_FOUND" {
		t.Fatalf("denied=%v %v", deniedRes.IsError, deniedData)
	}

	lease := getMap(nextData["lease"])
	missingRes, missingData := mcpCall(t, client, "complete_task", map[string]any{
		"lease_id": getStr(lease["id"]), "fencing_token": lease["fencing_token"], "summary": "no proof",
	})
	if !missingRes.IsError || getStr(getMap(missingData["error"])["code"]) != "VERIFICATION_NOT_SATISFIED" {
		t.Fatalf("missing evidence=%v %v", missingRes.IsError, missingData)
	}

	completeArgs := map[string]any{
		"lease_id": getStr(lease["id"]), "fencing_token": lease["fencing_token"],
		"summary": "foo tests added",
		"verification": map[string]any{"checks": []any{
			map[string]any{"name": "go test ./...", "type": "tests", "status": "passed"},
		}},
		"usage": map[string]any{
			"uncached_input_tokens": 1000, "cache_read_input_tokens": 4000, "output_tokens": 600,
		},
		"request_id": "mcp-complete-1",
	}
	completeRes, completeData := mcpCall(t, client, "complete_task", completeArgs)
	if completeRes.IsError || getBool(completeData["accepted"]) != true ||
		getStr(completeData["task_id"]) != getStr(hot["id"]) || getStr(completeData["lease_status"]) != "completed" ||
		getStr(completeData["task_status"]) != "done" {
		t.Fatalf("complete=%v %v", completeRes.IsError, completeData)
	}
	if r := asStringSlice(completeData["reason_codes"]); len(r) != 1 || r[0] != "EVIDENCE_SATISFIED" {
		t.Fatalf("complete reasons=%v", r)
	}
	completeReplayRes, completeReplayData := mcpCall(t, client, "complete_task", completeArgs)
	if completeReplayRes.IsError || !reflect.DeepEqual(completeReplayData, completeData) {
		t.Fatalf("complete replay mismatch:\n%v\n%v", completeReplayData, completeData)
	}

	usageRes, usageData := mcpCall(t, client, "report_usage", map[string]any{
		"usage":          map[string]any{"uncached_input_tokens": 100, "cache_read_input_tokens": 1000, "output_tokens": 50},
		"artifacts_read": []any{map[string]any{"artifact_id": fooID}},
	})
	if usageRes.IsError || getBool(usageData["accepted"]) != true || getNum(usageData["budget_spent_usd"]) <= 0 ||
		getNum(usageData["manifest_revision"]) != 2 {
		t.Fatalf("report_usage=%v %v", usageRes.IsError, usageData)
	}

	manifest := api.request("GET", "/v1/sessions/"+sid+"/context-manifest", reqOpts{Token: token})
	if getNum(manifest.Body["revision"]) != getNum(usageData["manifest_revision"]) {
		t.Fatalf("manifest revision=%v, usage=%v", manifest.Body["revision"], usageData["manifest_revision"])
	}
	var fooState, testState string
	for _, raw := range getSlice(manifest.Body["entries"]) {
		entry := getMap(raw)
		if getStr(entry["artifact_id"]) == fooID {
			fooState = getStr(entry["state"])
		}
		if getStr(entry["artifact_id"]) == testID {
			testState = getStr(entry["state"])
		}
	}
	if fooState != "in_context" || (testState != "" && testState != "unknown") {
		t.Fatalf("manifest states foo=%q test=%q entries=%v", fooState, testState, manifest.Body["entries"])
	}

	peekNoTask, _ := mcpCall(t, client, "peek_next", map[string]any{})
	if peekNoTask.IsError {
		t.Fatalf("final peek error=%v", peekNoTask.StructuredContent)
	}
}

func TestMCPRejectsMissingAndAdminTokens(t *testing.T) {
	resetDB(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	req, _ := http.NewRequest("POST", testServer.URL+"/v1/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("no auth request: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != 401 && res.StatusCode != 403 {
		t.Fatalf("no auth status=%d", res.StatusCode)
	}
	req, _ = http.NewRequest("POST", testServer.URL+"/v1/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testAdmin)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("admin request: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != 401 && res.StatusCode != 403 {
		t.Fatalf("admin status=%d", res.StatusCode)
	}
}
