package httpapi_test

import (
	"testing"
)

func TestIngestTokenAndHooksTelemetryAdapter(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	ingest := testCfg.IngestToken
	if ingest == "" {
		t.Fatal("test config must define IngestToken")
	}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	fooID := getStr(getMap(foo["artifact"])["id"])
	pool := api.pool(nil)
	poolID := getStr(pool["id"])
	task := api.task(poolID, map[string]any{
		"title": "Hooks telemetry task", "priority": 60,
		"context_needs": []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}},
	})
	token, sid, _ := api.session([]string{poolID}, nil)
	_, sidB, _ := api.session([]string{poolID}, nil)
	tokenB, _, _ := api.session([]string{poolID}, nil)
	_ = sidB

	// No token -> 401.
	noAuth := api.request("POST", "/v1/adapters/hooks/"+sid, reqOpts{NoAuth: true, Body: map[string]any{
		"events": []any{map[string]any{"hook": "reset"}},
	}})
	if noAuth.Status != 401 || errorCode(noAuth) != "UNAUTHENTICATED" {
		t.Fatalf("no auth hooks=%d %v", noAuth.Status, noAuth.Body)
	}

	// Ingest token can write trusted telemetry manifest for the session...
	put := api.request("PUT", "/v1/sessions/"+sid+"/context-manifest", reqOpts{
		Token: ingest,
		Body: map[string]any{
			"base_revision": 0, "source": "hooks", "used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.8},
			}},
		},
	})
	if put.Status != 200 || getNum(put.Body["manifest_revision"]) != 1 {
		t.Fatalf("ingest put manifest=%d %v", put.Status, put.Body)
	}
	gotManifest := api.request("GET", "/v1/sessions/"+sid+"/context-manifest", reqOpts{Token: ingest})
	if gotManifest.Status != 200 || getStr(gotManifest.Body["source"]) != "hooks" {
		t.Fatalf("ingest get manifest=%d %v", gotManifest.Status, gotManifest.Body)
	}
	// ...but cannot use runtime or admin endpoints.
	ingestNext := api.nextTask(ingest, sid, nil, map[string]string{"Idempotency-Key": "ingest-next"})
	if ingestNext.Status != 403 || errorCode(ingestNext) != "FORBIDDEN" {
		t.Fatalf("ingest next_task=%d %v", ingestNext.Status, ingestNext.Body)
	}
	ingestPools := api.request("GET", "/v1/pools", reqOpts{Token: ingest})
	if ingestPools.Status != 403 {
		t.Fatalf("ingest pools=%d %v", ingestPools.Status, ingestPools.Body)
	}
	ingestContext := api.request("POST", "/v1/sessions/"+sid+"/context", reqOpts{
		Token: ingest, Body: map[string]any{"artifact_id": fooID, "mode": "full"},
	})
	if ingestContext.Status != 403 {
		t.Fatalf("ingest context=%d %v", ingestContext.Status, ingestContext.Body)
	}
	// Session token still cannot spoof trusted telemetry sources.
	spoof := api.request("PUT", "/v1/sessions/"+sid+"/context-manifest", reqOpts{
		Token: token, Body: map[string]any{"base_revision": 1, "source": "gateway", "entries": []any{}},
	})
	if spoof.Status != 403 {
		t.Fatalf("session spoof=%d %v", spoof.Status, spoof.Body)
	}

	// Hooks batch from ingest token: map tool calls, usage and compaction.
	hooks := api.request("POST", "/v1/adapters/hooks/"+sid, reqOpts{
		Token: ingest,
		Body: map[string]any{
			"source": "hooks", "repo_ref": "repo://shop/", "repo_root": "/workspace/shop",
			"events": []any{
				map[string]any{"hook": "PostToolUse", "tool": "Read", "file_path": "/workspace/shop/foo.go", "tokens": 1800, "cache_state": "hot"},
				map[string]any{"hook": "post_tool_use", "tool": "Read", "file_path": "/workspace/shop/missing.go"},
				map[string]any{"hook": "post_tool_use", "tool": "Edit", "file_path": "/workspace/shop/foo.go"},
				map[string]any{"hook": "PreToolUse", "tool": "Read", "file_path": "/workspace/shop/foo.go"},
				map[string]any{"hook": "usage", "usage": map[string]any{
					"uncached_input_tokens": 1000, "cache_read_input_tokens": 5000, "output_tokens": 200,
				}},
				map[string]any{"hook": "pre_compact", "retained_artifact_ids": []any{}},
			},
		},
	})
	if hooks.Status != 200 {
		t.Fatalf("hooks=%d %v", hooks.Status, hooks.Body)
	}
	if getNum(hooks.Body["accepted"]) != 6 || getNum(hooks.Body["applied_events"]) != 4 ||
		getNum(hooks.Body["ignored"]) != 1 || getNum(hooks.Body["unmatched"]) != 1 ||
		getStr(hooks.Body["source"]) != "hooks" || getNum(hooks.Body["manifest_revision"]) != 2 ||
		getNum(hooks.Body["estimated_cost_usd"]) != 0.0075 || getNum(hooks.Body["budget_spent_usd"]) != 0.0075 {
		t.Fatalf("hooks response=%v", hooks.Body)
	}
	mapped := getMap(hooks.Body["mapped"])
	if getNum(mapped["artifacts_seen"]) != 1 || getNum(mapped["artifacts_written"]) != 1 ||
		getNum(mapped["usage"]) != 1 || getNum(mapped["compaction"]) != 1 || getNum(mapped["reset"]) != 0 {
		t.Fatalf("hooks mapped=%v", mapped)
	}
	manifest := api.request("GET", "/v1/sessions/"+sid+"/context-manifest", reqOpts{Token: token})
	entries := getSlice(manifest.Body["entries"])
	if getNum(manifest.Body["revision"]) != 2 || len(entries) != 1 {
		t.Fatalf("manifest after hooks=%v", manifest.Body)
	}
	entry := getMap(entries[0])
	cache := getMap(entry["cache"])
	if getStr(entry["artifact_id"]) != fooID || getStr(entry["state"]) != "unknown" ||
		getStr(cache["state"]) != "cold" || getNum(cache["confidence"]) != 0 {
		t.Fatalf("entry after write+compaction=%v", entry)
	}
	sess := api.request("GET", "/v1/sessions/"+sid, reqOpts{Token: token})
	if getNum(getMap(sess.Body["budget"])["spent_usd"]) != 0.0075 {
		t.Fatalf("session budget after usage=%v", sess.Body["budget"])
	}

	// Session token may call hooks for its own session, but is downgraded to
	// self_report (cache confidence 0.4, never AFFINITY_HOT).
	selfHooks := api.request("POST", "/v1/adapters/hooks/"+sid, reqOpts{
		Token: token,
		Body: map[string]any{
			"source": "hooks", "repo_ref": "repo://shop/", "repo_root": "/workspace/shop",
			"events": []any{map[string]any{
				"hook": "post_tool_use", "tool": "Read", "file_path": "/workspace/shop/foo.go", "cache_state": "hot",
			}},
		},
	})
	if selfHooks.Status != 200 || getStr(selfHooks.Body["source"]) != "self_report" ||
		getNum(selfHooks.Body["manifest_revision"]) != 3 || getNum(selfHooks.Body["estimated_cost_usd"]) != 0 {
		t.Fatalf("self hooks=%d %v", selfHooks.Status, selfHooks.Body)
	}
	manifest = api.request("GET", "/v1/sessions/"+sid+"/context-manifest", reqOpts{Token: token})
	entry = getMap(getSlice(manifest.Body["entries"])[0])
	cache = getMap(entry["cache"])
	if getStr(entry["state"]) != "in_context" || getStr(cache["state"]) != "hot" || getNum(cache["confidence"]) != 0.4 {
		t.Fatalf("entry after self hook=%v", entry)
	}

	// Self-reported cache state gets the fresh, not hot, affinity weight.
	next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "hooks-next-1"})
	if next.Status != 200 || getStr(next.Body["result"]) != "task" || getStr(getMap(next.Body["task"])["id"]) != getStr(task["id"]) {
		t.Fatalf("next after hooks=%d %v", next.Status, next.Body)
	}
	delta := getMap(next.Body["context_delta"])
	avail := getSlice(delta["already_available"])
	if len(avail) != 1 || getStr(getMap(avail[0])["artifact_id"]) != fooID {
		t.Fatalf("delta already_available=%v", avail)
	}
	reasons := asStringSlice(next.Body["reason_codes"])
	if !containsStrSlice(reasons, "AFFINITY_FRESH") || containsStrSlice(reasons, "AFFINITY_HOT") {
		t.Fatalf("self-reported affinity reasons=%v", reasons)
	}
	lease := getMap(next.Body["lease"])
	complete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: token,
		Body:  map[string]any{"fencing_token": lease["fencing_token"], "summary": "done", "verification": passedTestsCheck()},
	})
	if complete.Status != 200 || getStr(complete.Body["task_status"]) != "done" {
		t.Fatalf("complete=%d %v", complete.Status, complete.Body)
	}

	// Ingest token may write a trusted gateway manifest for another session.
	gateway := api.request("PUT", "/v1/sessions/"+sidB+"/context-manifest", reqOpts{
		Token: ingest,
		Body:  map[string]any{"base_revision": 0, "source": "gateway", "used_tokens": 0, "entries": []any{}},
	})
	if gateway.Status != 200 || getNum(gateway.Body["manifest_revision"]) != 1 {
		t.Fatalf("gateway manifest=%d %v", gateway.Status, gateway.Body)
	}
	gManifest := api.request("GET", "/v1/sessions/"+sidB+"/context-manifest", reqOpts{Token: ingest})
	if getStr(gManifest.Body["source"]) != "gateway" {
		t.Fatalf("gateway manifest source=%v", gManifest.Body)
	}

	// Session isolation and validation.
	crossSession := api.request("POST", "/v1/adapters/hooks/"+sid, reqOpts{
		Token: tokenB,
		Body:  map[string]any{"events": []any{map[string]any{"hook": "reset"}}},
	})
	if crossSession.Status != 403 || errorCode(crossSession) != "FORBIDDEN" {
		t.Fatalf("cross-session hooks=%d %v", crossSession.Status, crossSession.Body)
	}
	emptyEvents := api.request("POST", "/v1/adapters/hooks/"+sid, reqOpts{
		Token: ingest, Body: map[string]any{"events": []any{}},
	})
	if emptyEvents.Status != 422 || errorCode(emptyEvents) != "VALIDATION_ERROR" {
		t.Fatalf("empty hooks=%d %v", emptyEvents.Status, emptyEvents.Body)
	}
	badCache := api.request("POST", "/v1/adapters/hooks/"+sid, reqOpts{
		Token: ingest,
		Body: map[string]any{"events": []any{map[string]any{
			"hook": "post_tool_use", "tool": "Read", "cache_state": "blazing",
		}}},
	})
	if badCache.Status != 422 || errorCode(badCache) != "VALIDATION_ERROR" {
		t.Fatalf("bad cache hooks=%d %v", badCache.Status, badCache.Body)
	}
	badSource := api.request("POST", "/v1/adapters/hooks/"+sid, reqOpts{
		Token: ingest,
		Body:  map[string]any{"source": "not-a-source", "events": []any{map[string]any{"hook": "reset"}}},
	})
	if badSource.Status != 422 || errorCode(badSource) != "VALIDATION_ERROR" {
		t.Fatalf("bad source hooks=%d %v", badSource.Status, badSource.Body)
	}
}
