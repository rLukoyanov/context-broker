package httpapi_test

import (
	"testing"
)

func TestBatchPlannerMatchesSessionsAndPreviewOnly(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	bar := api.artifact("repo://shop/bar.go", "v1", map[string]any{"size_tokens": 20000})
	fooID := getStr(getMap(foo["artifact"])["id"])
	barID := getStr(getMap(bar["artifact"])["id"])
	pool := api.pool(map[string]any{"max_active_leases": 10, "per_session_max_leases": 1})
	poolID := getStr(pool["id"])
	hot := api.task(poolID, map[string]any{
		"title": "Hot foo task", "priority": 55, "value": 3, "capabilities": []any{"testing"},
		"context_needs": []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}},
	})
	cold := api.task(poolID, map[string]any{
		"title": "Cold bar task", "priority": 95, "value": 4, "capabilities": []any{"testing"},
		"context_needs": []any{map[string]any{"artifact_id": barID, "necessity": "must", "operation": "read"}},
	})
	_, s1, _ := api.session([]string{poolID}, map[string]any{
		"initial_manifest": map[string]any{
			"used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	})
	_, s2, _ := api.session([]string{poolID}, nil)

	res := api.request("POST", "/v1/batch-planner/plan", reqOpts{Body: map[string]any{"pool_ids": []any{poolID}}})
	if res.Status != 200 || getStr(res.Body["policy"]) != "batch_local_search_v0" {
		t.Fatalf("plan=%d %v", res.Status, res.Body)
	}
	assignments := getSlice(res.Body["assignments"])
	if len(assignments) != 2 {
		t.Fatalf("assignments=%v", assignments)
	}
	bySession := map[string]map[string]any{}
	for _, raw := range assignments {
		a := getMap(raw)
		bySession[getStr(a["session_id"])] = a
	}
	a1, ok := bySession[s1]
	if !ok {
		t.Fatalf("no assignment for s1: %v", assignments)
	}
	if getStr(a1["task_id"]) != getStr(hot["id"]) || getBool(a1["fallback"]) ||
		!containsStrSlice(asStringSlice(a1["reason_codes"]), "AFFINITY_HOT") ||
		getNum(a1["estimated_new_context_tokens"]) != 0 || getStr(a1["session_policy"]) != "context" {
		t.Fatalf("s1 assignment=%v", a1)
	}
	a2, ok := bySession[s2]
	if !ok {
		t.Fatalf("no assignment for s2: %v", assignments)
	}
	if getStr(a2["task_id"]) != getStr(cold["id"]) || !getBool(a2["fallback"]) ||
		!containsStrSlice(asStringSlice(a2["reason_codes"]), "FALLBACK_PRIORITY") ||
		getNum(a2["estimated_new_context_tokens"]) != 20000 || getNum(a2["estimated_cost_usd"]) <= 0 {
		t.Fatalf("s2 assignment=%v", a2)
	}
	summary := getMap(res.Body["summary"])
	if getNum(summary["assigned"]) != 2 || getNum(summary["unassigned_tasks"]) != 0 ||
		getNum(summary["tasks_considered"]) != 2 || getNum(summary["slots"]) != 2 ||
		getNum(summary["optimized_score"]) < getNum(summary["greedy_score"]) {
		t.Fatalf("summary=%v", summary)
	}

	// Preview must not lease tasks or write decisions.
	for _, id := range []string{getStr(hot["id"]), getStr(cold["id"])} {
		task := api.request("GET", "/v1/tasks/"+id, reqOpts{})
		if getStr(task.Body["status"]) != "ready" {
			t.Fatalf("task %s changed by plan: %v", id, task.Body["status"])
		}
	}
	decisions := api.request("GET", "/v1/sessions/"+s1+"/decisions", reqOpts{})
	if decisions.Status != 200 || len(getSlice(decisions.Body["items"])) != 0 {
		t.Fatalf("plan wrote decisions: %v", decisions.Body)
	}

	// Session filter: plan only for s1 -> hot task wins.
	one := api.request("POST", "/v1/batch-planner/plan", reqOpts{Body: map[string]any{"session_ids": []any{s1}}})
	if one.Status != 200 || len(getSlice(one.Body["assignments"])) != 1 ||
		getStr(getMap(getSlice(one.Body["assignments"])[0])["task_id"]) != getStr(hot["id"]) {
		t.Fatalf("single-session plan=%d %v", one.Status, one.Body)
	}

	// Validation and auth.
	bad := api.request("POST", "/v1/batch-planner/plan", reqOpts{Body: map[string]any{"max_sessions": 0}})
	if bad.Status != 422 || errorCode(bad) != "VALIDATION_ERROR" {
		t.Fatalf("bad plan=%d %v", bad.Status, bad.Body)
	}
	missing := api.request("POST", "/v1/batch-planner/plan", reqOpts{Body: map[string]any{"session_ids": []any{"sess_missing"}}})
	if missing.Status != 404 || errorCode(missing) != "NOT_FOUND" {
		t.Fatalf("missing session plan=%d %v", missing.Status, missing.Body)
	}
	tok, _, _ := api.session([]string{poolID}, nil)
	denied := api.request("POST", "/v1/batch-planner/plan", reqOpts{Token: tok, Body: map[string]any{}})
	if denied.Status != 403 {
		t.Fatalf("session plan=%d %v", denied.Status, denied.Body)
	}
}

func TestBatchPlannerRespectsWriteLocksAndPoolCapacity(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	poolA := api.pool(map[string]any{"max_active_leases": 5, "per_session_max_leases": 1})
	poolAID := getStr(poolA["id"])
	tL1 := api.task(poolAID, map[string]any{
		"title": "Write locked 1", "priority": 70, "capabilities": []any{"testing"},
		"write_scope": []any{"repo://shop/shared.go"},
	})
	tL2 := api.task(poolAID, map[string]any{
		"title": "Write locked 2", "priority": 60, "capabilities": []any{"testing"},
		"write_scope": []any{"repo://shop/shared.go"},
	})
	tFree := api.task(poolAID, map[string]any{
		"title": "Independent task", "priority": 50, "capabilities": []any{"testing"},
	})
	_, _, _ = api.session([]string{poolAID}, nil)
	_, _, _ = api.session([]string{poolAID}, nil)
	planA := api.request("POST", "/v1/batch-planner/plan", reqOpts{Body: map[string]any{"pool_ids": []any{poolAID}}})
	if planA.Status != 200 {
		t.Fatalf("planA=%d %v", planA.Status, planA.Body)
	}
	assignedTasks := map[string]bool{}
	for _, raw := range getSlice(planA.Body["assignments"]) {
		assignedTasks[getStr(getMap(raw)["task_id"])] = true
	}
	if len(assignedTasks) != 2 || !assignedTasks[getStr(tL1["id"])] || !assignedTasks[getStr(tFree["id"])] || assignedTasks[getStr(tL2["id"])] {
		t.Fatalf("expected tL1 + tFree assigned (conflicting tL2 skipped), got %v", assignedTasks)
	}

	// Pool capacity: only one active lease allowed -> only one task planned.
	poolB := api.pool(map[string]any{"max_active_leases": 1, "per_session_max_leases": 1})
	poolBID := getStr(poolB["id"])
	tB1 := api.task(poolBID, map[string]any{"title": "Cap task 1", "priority": 20, "capabilities": []any{"testing"}})
	api.task(poolBID, map[string]any{"title": "Cap task 2", "priority": 10, "capabilities": []any{"testing"}})
	_, _, _ = api.session([]string{poolBID}, nil)
	_, _, _ = api.session([]string{poolBID}, nil)
	planB := api.request("POST", "/v1/batch-planner/plan", reqOpts{Body: map[string]any{"pool_ids": []any{poolBID}}})
	if planB.Status != 200 {
		t.Fatalf("planB=%d %v", planB.Status, planB.Body)
	}
	assignmentsB := getSlice(planB.Body["assignments"])
	if len(assignmentsB) != 1 || getStr(getMap(assignmentsB[0])["task_id"]) != getStr(tB1["id"]) {
		t.Fatalf("pool capacity plan=%v, want only %s", assignmentsB, tB1["id"])
	}
	summaryB := getMap(planB.Body["summary"])
	if getNum(summaryB["unassigned_tasks"]) != 1 {
		t.Fatalf("pool capacity summary=%v", summaryB)
	}
}
