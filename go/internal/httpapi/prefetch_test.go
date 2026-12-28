package httpapi_test

import "testing"

func TestPrefetchPlansNextTasksAndArtifactsWithoutMutating(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	bar := api.artifact("repo://shop/bar.go", "v1", map[string]any{"size_tokens": 5000})
	fooID := getStr(getMap(foo["artifact"])["id"])
	barID := getStr(getMap(bar["artifact"])["id"])
	pool := api.pool(map[string]any{"max_active_leases": 10, "per_session_max_leases": 1})
	poolID := getStr(pool["id"])
	fooNeeds := []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}}
	barNeeds := []any{map[string]any{"artifact_id": barID, "necessity": "must", "operation": "read"}}
	t1 := api.task(poolID, map[string]any{
		"title": "Current task", "priority": 80, "capabilities": []any{"testing"},
		"context_needs": fooNeeds, "write_scope": []any{"repo://shop/foo.go"},
	})
	t2 := api.task(poolID, map[string]any{
		"title": "Next same file", "priority": 50, "capabilities": []any{"testing"},
		"context_needs": fooNeeds, "write_scope": []any{"repo://shop/foo.go"},
	})
	t3 := api.task(poolID, map[string]any{
		"title": "Later cold bar", "priority": 40, "capabilities": []any{"testing"},
		"context_needs": barNeeds,
	})
	token, sid, _ := api.session([]string{poolID}, map[string]any{
		"initial_manifest": map[string]any{
			"used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	})
	next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "prefetch-next-1"})
	if next.Status != 200 || getStr(getMap(next.Body["task"])["id"]) != getStr(t1["id"]) {
		t.Fatalf("next=%d %v", next.Status, next.Body)
	}
	lease := getMap(next.Body["lease"])
	// With per_session_max_leases=1 and an active lease, ordinary next_task is
	// blocked, while prefetch plans for after the current lease finishes.
	blocked := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "prefetch-next-blocked"})
	if blocked.Status != 409 || errorCode(blocked) != "LEASE_LIMIT_REACHED" {
		t.Fatalf("blocked next=%d %v", blocked.Status, blocked.Body)
	}

	plan := api.request("GET", "/v1/sessions/"+sid+"/prefetch?limit=2", reqOpts{Token: token})
	if plan.Status != 200 || getStr(plan.Body["result"]) != "plan" ||
		getStr(plan.Body["scheduler_policy"]) != "context" {
		t.Fatalf("prefetch=%d %v", plan.Status, plan.Body)
	}
	upcoming := getSlice(plan.Body["upcoming"])
	if len(upcoming) != 2 {
		t.Fatalf("upcoming=%v", upcoming)
	}
	u1, u2 := getMap(upcoming[0]), getMap(upcoming[1])
	if getStr(u1["task_id"]) != getStr(t2["id"]) || getStr(u2["task_id"]) != getStr(t3["id"]) {
		t.Fatalf("unexpected order: %v", upcoming)
	}
	// The session's own active write lock on foo.go must not exclude t2.
	if getBool(u1["fallback"]) || getNum(u1["estimated_new_context_tokens"]) != 0 ||
		u2["context_delta"] == nil || getNum(u2["estimated_new_context_tokens"]) != 5000 {
		t.Fatalf("upcoming[0]=%v upcoming[1]=%v", u1, u2)
	}
	prefetch := getSlice(plan.Body["prefetch"])
	if len(prefetch) != 1 {
		t.Fatalf("prefetch=%v", prefetch)
	}
	pf := getMap(prefetch[0])
	if getStr(pf["artifact_id"]) != barID || getStr(pf["ref"]) != "repo://shop/bar.go" ||
		getStr(pf["version"]) != "v1" || getStr(pf["action"]) != "read" || getStr(pf["necessity"]) != "must" ||
		getNum(pf["tokens"]) != 5000 || !containsStrSlice(asStringSlice(pf["for_task_ids"]), getStr(t3["id"])) {
		t.Fatalf("prefetch item=%v", pf)
	}

	// Preview only: tasks remain ready, the active lease is untouched and no
	// decision is written.
	task2 := api.request("GET", "/v1/tasks/"+getStr(t2["id"]), reqOpts{})
	if getStr(task2.Body["status"]) != "ready" {
		t.Fatalf("t2 changed by prefetch: %v", task2.Body["status"])
	}
	leaseAfter := api.request("GET", "/v1/leases/"+getStr(lease["id"]), reqOpts{Token: token})
	if getStr(leaseAfter.Body["status"]) != "active" {
		t.Fatalf("lease changed by prefetch: %v", leaseAfter.Body)
	}
	decisions := api.request("GET", "/v1/sessions/"+sid+"/decisions", reqOpts{Token: token})
	if items := getSlice(decisions.Body["items"]); len(items) != 1 { // only the original next_task decision
		t.Fatalf("decision items after prefetch=%d body=%v", len(items), decisions.Body)
	}

	// limit=1 only looks at t2 (no new artifacts to read).
	one := api.request("GET", "/v1/sessions/"+sid+"/prefetch?limit=1", reqOpts{Token: token})
	if one.Status != 200 || len(getSlice(one.Body["upcoming"])) != 1 || len(getSlice(one.Body["prefetch"])) != 0 {
		t.Fatalf("limit=1 plan=%d %v", one.Status, one.Body)
	}
	// Admin access allowed; other session token forbidden; invalid limit 422.
	if admin := api.request("GET", "/v1/sessions/"+sid+"/prefetch", reqOpts{}); admin.Status != 200 {
		t.Fatalf("admin prefetch=%d %v", admin.Status, admin.Body)
	}
	otherTok, _, _ := api.session([]string{poolID}, nil)
	if denied := api.request("GET", "/v1/sessions/"+sid+"/prefetch", reqOpts{Token: otherTok}); denied.Status != 403 {
		t.Fatalf("other session prefetch=%d %v", denied.Status, denied.Body)
	}
	for _, bad := range []string{"0", "11", "abc"} {
		res := api.request("GET", "/v1/sessions/"+sid+"/prefetch?limit="+bad, reqOpts{Token: token})
		if res.Status != 422 || errorCode(res) != "VALIDATION_ERROR" {
			t.Fatalf("limit=%s status=%d body=%v", bad, res.Status, res.Body)
		}
	}

	// Empty pool -> no_task with reasons and empty plans.
	emptyPool := api.pool(map[string]any{"name": "empty-pool", "max_active_leases": 5})
	emptyTok, emptySid, _ := api.session([]string{getStr(emptyPool["id"])}, nil)
	empty := api.request("GET", "/v1/sessions/"+emptySid+"/prefetch", reqOpts{Token: emptyTok})
	if empty.Status != 200 || getStr(empty.Body["result"]) != "no_task" ||
		!containsStrSlice(asStringSlice(empty.Body["reason_codes"]), "NO_READY_TASKS") ||
		len(getSlice(empty.Body["upcoming"])) != 0 || len(getSlice(empty.Body["prefetch"])) != 0 {
		t.Fatalf("empty prefetch=%d %v", empty.Status, empty.Body)
	}

	// Closed session -> 409 SESSION_CLOSED.
	closed := api.request("POST", "/v1/sessions/"+sid+"/close", reqOpts{Token: token, Body: map[string]any{"revoke_leases": true}})
	if closed.Status != 200 {
		t.Fatalf("close=%d %v", closed.Status, closed.Body)
	}
	afterClose := api.request("GET", "/v1/sessions/"+sid+"/prefetch", reqOpts{Token: token})
	if afterClose.Status != 409 || errorCode(afterClose) != "SESSION_CLOSED" {
		t.Fatalf("closed prefetch=%d %v", afterClose.Status, afterClose.Body)
	}
}
