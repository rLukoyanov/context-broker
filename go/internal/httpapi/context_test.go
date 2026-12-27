package httpapi_test

import (
	"strings"
	"testing"
)

func TestGetContextPinnedVersionDiffAndExcerpt(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	v1 := api.artifact("repo://shop/foo.go", "v1", map[string]any{
		"size_tokens": 30, "content": "package shop\nconst A = 1\nconst B = 2\n",
	})
	v2 := api.artifact("repo://shop/foo.go", "v2", map[string]any{
		"size_tokens": 40, "content": "package shop\nconst A = 1\nconst B = 42\nconst C = 3\n",
	})
	fooID := getStr(getMap(v1["artifact"])["id"])
	_ = v2
	pool := api.pool(nil)
	api.task(getStr(pool["id"]), map[string]any{
		"title": "Inspect foo",
		"context_needs": []any{map[string]any{
			"artifact_id": fooID, "necessity": "must", "operation": "read",
		}},
	})
	token, sid, _ := api.session([]string{getStr(pool["id"])}, nil)
	next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "ctx-next"})
	if next.Status != 200 {
		t.Fatalf("next=%d %v", next.Status, next.Body)
	}
	pinned := getSlice(getMap(next.Body["lease"])["pinned_artifacts"])
	if len(pinned) != 1 || getStr(getMap(pinned[0])["artifact_id"]) != fooID || getStr(getMap(pinned[0])["version"]) != "v2" {
		t.Fatalf("pinned=%v", pinned)
	}

	// A newer version appears after the lease; default get_context must use pinned v2.
	api.artifact("repo://shop/foo.go", "v3", map[string]any{"size_tokens": 10, "content": "package shop\nconst A = 99\n"})

	pinnedRes := api.request("POST", "/v1/sessions/"+sid+"/context", reqOpts{
		Token: token, Body: map[string]any{"artifact_id": fooID, "mode": "full", "max_tokens": 500},
	})
	if pinnedRes.Status != 200 || getStr(pinnedRes.Body["version"]) != "v2" || getStr(pinnedRes.Body["ref"]) != "repo://shop/foo.go" {
		t.Fatalf("pinned=%d %v", pinnedRes.Status, pinnedRes.Body)
	}
	content := getStr(pinnedRes.Body["content"])
	if !strings.Contains(content, "const B = 42") || strings.Contains(content, "const A = 99") || getBool(pinnedRes.Body["truncated"]) {
		t.Fatalf("pinned content=%q truncated=%v", content, pinnedRes.Body["truncated"])
	}

	oldRes := api.request("POST", "/v1/sessions/"+sid+"/context", reqOpts{
		Token: token, Body: map[string]any{"artifact_id": fooID, "version": "v1", "mode": "full", "max_tokens": 500},
	})
	if oldRes.Status != 200 || getStr(oldRes.Body["version"]) != "v1" || !strings.Contains(getStr(oldRes.Body["content"]), "const B = 2") {
		t.Fatalf("old=%d %v", oldRes.Status, oldRes.Body)
	}

	diffRes := api.request("POST", "/v1/sessions/"+sid+"/context", reqOpts{
		Token: token, Body: map[string]any{"artifact_id": fooID, "mode": "diff", "since_version": "v1", "max_tokens": 500},
	})
	diffContent := getStr(diffRes.Body["content"])
	if diffRes.Status != 200 || getStr(diffRes.Body["mode"]) != "diff" || getStr(diffRes.Body["version"]) != "v2" ||
		getStr(diffRes.Body["from_version"]) != "v1" {
		t.Fatalf("diff=%d %v", diffRes.Status, diffRes.Body)
	}
	if !strings.Contains(diffContent, "-const B = 2") || !strings.Contains(diffContent, "+const B = 42") {
		t.Fatalf("diff content=%q", diffContent)
	}

	excerpt := api.request("POST", "/v1/sessions/"+sid+"/context", reqOpts{
		Token: token,
		Body:  map[string]any{"artifact_id": fooID, "mode": "excerpt", "version": "v2", "focus": "B =", "max_tokens": 20},
	})
	if excerpt.Status != 200 || getStr(excerpt.Body["mode"]) != "excerpt" || !strings.Contains(getStr(excerpt.Body["content"]), "B = 42") {
		t.Fatalf("excerpt=%d %v", excerpt.Status, excerpt.Body)
	}

	missingSince := api.request("POST", "/v1/sessions/"+sid+"/context", reqOpts{
		Token: token, Body: map[string]any{"artifact_id": fooID, "mode": "diff"},
	})
	if missingSince.Status != 422 || errorCode(missingSince) != "VALIDATION_ERROR" {
		t.Fatalf("missingSince=%d %v", missingSince.Status, missingSince.Body)
	}
}
