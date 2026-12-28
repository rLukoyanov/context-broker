package httpapi_test

import (
	"net/url"
	"testing"
	"time"
)

func TestExperimentSummaryComparesPoliciesAndShadowAgreement(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	bar := api.artifact("repo://shop/bar.go", "v1", map[string]any{"size_tokens": 20000})
	fooID := getStr(getMap(foo["artifact"])["id"])
	barID := getStr(getMap(bar["artifact"])["id"])
	pool := api.pool(nil)
	poolID := getStr(pool["id"])
	usage := map[string]any{"uncached_input_tokens": 1000, "output_tokens": 100} // cost 0.0045

	// Context group: completes priority-90 task with evidence + usage.
	t1 := api.task(poolID, map[string]any{"title": "Context task", "priority": 90, "capabilities": []any{"testing"}})
	t2 := api.task(poolID, map[string]any{"title": "Baseline task", "priority": 50, "capabilities": []any{"testing"}})
	ctxTok, ctxSid, _ := api.session([]string{poolID}, nil)
	next := api.nextTask(ctxTok, ctxSid, nil, map[string]string{"Idempotency-Key": "exp-context-next-1"})
	if next.Status != 200 || getStr(getMap(next.Body["task"])["id"]) != getStr(t1["id"]) {
		t.Fatalf("context next=%d %v", next.Status, next.Body)
	}
	lease := getMap(next.Body["lease"])
	complete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: ctxTok,
		Body: map[string]any{
			"fencing_token": lease["fencing_token"], "summary": "done", "verification": passedTestsCheck(), "usage": usage,
		},
	})
	if complete.Status != 200 || getStr(complete.Body["task_status"]) != "done" {
		t.Fatalf("context complete=%d %v", complete.Status, complete.Body)
	}

	// Baseline group: one verified task and one failed task -> pass rate 0.5.
	baseTok, baseSid, _ := api.session([]string{poolID}, map[string]any{"scheduler_policy": "baseline"})
	nextB := api.nextTask(baseTok, baseSid, nil, map[string]string{"Idempotency-Key": "exp-baseline-next-1"})
	if nextB.Status != 200 || getStr(getMap(nextB.Body["task"])["id"]) != getStr(t2["id"]) {
		t.Fatalf("baseline next=%d %v", nextB.Status, nextB.Body)
	}
	leaseB := getMap(nextB.Body["lease"])
	completeB := api.request("POST", "/v1/leases/"+getStr(leaseB["id"])+"/complete", reqOpts{
		Token: baseTok,
		Body: map[string]any{
			"fencing_token": leaseB["fencing_token"], "summary": "done", "verification": passedTestsCheck(), "usage": usage,
		},
	})
	if completeB.Status != 200 || getStr(completeB.Body["task_status"]) != "done" {
		t.Fatalf("baseline complete=%d %v", completeB.Status, completeB.Body)
	}
	tFail := api.task(poolID, map[string]any{"title": "Will fail", "priority": 10, "max_failures": 1, "capabilities": []any{"testing"}})
	nextFail := api.nextTask(baseTok, baseSid, nil, map[string]string{"Idempotency-Key": "exp-baseline-next-2"})
	if getStr(getMap(nextFail.Body["task"])["id"]) != getStr(tFail["id"]) {
		t.Fatalf("baseline fail task=%v", nextFail.Body["task"])
	}
	leaseFail := getMap(nextFail.Body["lease"])
	failRes := api.request("POST", "/v1/leases/"+getStr(leaseFail["id"])+"/fail", reqOpts{
		Token: baseTok,
		Body: map[string]any{
			"fencing_token": leaseFail["fencing_token"], "failure_class": "other", "summary": "cannot", "retry_requested": false,
		},
	})
	if failRes.Status != 200 || getStr(failRes.Body["task_status"]) != "failed" {
		t.Fatalf("baseline fail=%d %v", failRes.Status, failRes.Body)
	}

	// Shadow group: first decision disagrees (baseline cold vs recommended hot),
	// second decision agrees (only hot remains).
	api.task(poolID, map[string]any{
		"title": "Hot foo task", "priority": 55, "capabilities": []any{"testing"},
		"context_needs": []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}},
	})
	api.task(poolID, map[string]any{
		"title": "Cold bar task", "priority": 95, "capabilities": []any{"testing"},
		"context_needs": []any{map[string]any{"artifact_id": barID, "necessity": "must", "operation": "read"}},
	})
	shadowTok, shadowSid, _ := api.session([]string{poolID}, map[string]any{
		"scheduler_policy": "shadow",
		"initial_manifest": map[string]any{
			"used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	})
	nextS1 := api.nextTask(shadowTok, shadowSid, nil, map[string]string{"Idempotency-Key": "exp-shadow-next-1"})
	if nextS1.Status != 200 || getStr(nextS1.Body["result"]) != "task" {
		t.Fatalf("shadow next1=%d %v", nextS1.Status, nextS1.Body)
	}
	// The issued task is the cold bar task; complete it.
	leaseS1 := getMap(nextS1.Body["lease"])
	if getStr(getMap(nextS1.Body["task"])["title"]) != "Cold bar task" {
		t.Fatalf("shadow issued %v, want cold bar task", nextS1.Body["task"])
	}
	completeS1 := api.request("POST", "/v1/leases/"+getStr(leaseS1["id"])+"/complete", reqOpts{
		Token: shadowTok,
		Body: map[string]any{
			"fencing_token": leaseS1["fencing_token"], "summary": "done", "verification": passedTestsCheck(), "usage": usage,
		},
	})
	if completeS1.Status != 200 || getStr(completeS1.Body["task_status"]) != "done" {
		t.Fatalf("shadow complete=%d %v", completeS1.Status, completeS1.Body)
	}
	nextS2 := api.nextTask(shadowTok, shadowSid, nil, map[string]string{"Idempotency-Key": "exp-shadow-next-2"})
	if nextS2.Status != 200 || getStr(nextS2.Body["result"]) != "task" {
		t.Fatalf("shadow next2=%d %v", nextS2.Status, nextS2.Body)
	}
	if getStr(getMap(nextS2.Body["task"])["title"]) != "Hot foo task" {
		t.Fatalf("shadow second task=%v", nextS2.Body["task"])
	}

	from := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	to := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	q := url.Values{"from": {from}, "to": {to}}
	res := api.request("GET", "/v1/metrics/experiments?"+q.Encode(), reqOpts{})
	if res.Status != 200 {
		t.Fatalf("experiments=%d %v", res.Status, res.Body)
	}
	groups := getSlice(res.Body["groups"])
	if len(groups) != 3 {
		t.Fatalf("groups=%v", groups)
	}
	byPolicy := map[string]map[string]any{}
	for _, raw := range groups {
		g := getMap(raw)
		byPolicy[getStr(g["policy"])] = g
	}

	ctxG := byPolicy["context"]
	if ctxG == nil || getNum(ctxG["sessions"]) != 1 || getNum(ctxG["verified_tasks"]) != 1 ||
		getNum(ctxG["failed_tasks"]) != 0 || getNum(ctxG["total_cost_usd"]) != 0.0045 ||
		getNum(ctxG["cost_per_verified_task_usd"]) != 0.0045 || getNum(ctxG["pass_rate"]) != 1 ||
		getNum(ctxG["rework_rate"]) != 0 || getNum(ctxG["tokens_per_verified_task"]) != 1100 {
		t.Fatalf("context group=%v", ctxG)
	}
	if _, ok := ctxG["p95_wait_seconds"].(float64); !ok {
		t.Fatalf("context p95 wait missing: %v", ctxG["p95_wait_seconds"])
	}
	tokens := getMap(ctxG["tokens"])
	if getNum(tokens["uncached_input"]) != 1000 || getNum(tokens["output"]) != 100 {
		t.Fatalf("context tokens=%v", tokens)
	}
	if d := getMap(ctxG["decisions"]); getNum(d["leased"]) != 1 || getNum(d["no_task"]) != 0 || getNum(d["preview"]) != 0 {
		t.Fatalf("context decisions=%v", d)
	}
	if sh := getMap(ctxG["shadow"]); getNum(sh["recommendation_decisions"]) != 0 || sh["agreement_rate"] != nil {
		t.Fatalf("context shadow=%v", sh)
	}

	baseG := byPolicy["baseline"]
	if baseG == nil || getNum(baseG["sessions"]) != 1 || getNum(baseG["verified_tasks"]) != 1 ||
		getNum(baseG["failed_tasks"]) != 1 || getNum(baseG["total_cost_usd"]) != 0.0045 ||
		getNum(baseG["cost_per_verified_task_usd"]) != 0.0045 || getNum(baseG["pass_rate"]) != 0.5 {
		t.Fatalf("baseline group=%v", baseG)
	}
	if d := getMap(baseG["decisions"]); getNum(d["leased"]) != 2 {
		t.Fatalf("baseline decisions=%v", d)
	}

	shadowG := byPolicy["shadow"]
	if shadowG == nil || getNum(shadowG["sessions"]) != 1 || getNum(shadowG["verified_tasks"]) != 1 ||
		getNum(shadowG["failed_tasks"]) != 0 || getNum(shadowG["total_cost_usd"]) != 0.0045 ||
		getNum(shadowG["pass_rate"]) != 1 {
		t.Fatalf("shadow group=%v", shadowG)
	}
	if d := getMap(shadowG["decisions"]); getNum(d["leased"]) != 2 {
		t.Fatalf("shadow decisions=%v", d)
	}
	sh := getMap(shadowG["shadow"])
	if getNum(sh["recommendation_decisions"]) != 2 || getNum(sh["agreements"]) != 1 ||
		getNum(sh["disagreements"]) != 1 || getNum(sh["agreement_rate"]) != 0.5 ||
		getNum(sh["recommended_tasks_total"]) != 1 || getNum(sh["recommended_tasks_done"]) != 0 ||
		getNum(sh["selected_tasks_total"]) != 2 || getNum(sh["selected_tasks_done"]) != 1 {
		t.Fatalf("shadow stats=%v", sh)
	}

	// Pool filter: existing pool keeps counts, unknown pool yields zero task counts
	// (sessions/decisions are workspace-scoped).
	qPool := url.Values{"from": {from}, "to": {to}, "pool_id": {poolID}}
	filtered := api.request("GET", "/v1/metrics/experiments?"+qPool.Encode(), reqOpts{})
	if filtered.Status != 200 || getNum(getMap(getSlice(filtered.Body["groups"])[2])["verified_tasks"]) != 1 {
		t.Fatalf("filtered experiments=%d %v", filtered.Status, filtered.Body)
	}
	qMissing := url.Values{"from": {from}, "to": {to}, "pool_id": {"pool_missing"}}
	missing := api.request("GET", "/v1/metrics/experiments?"+qMissing.Encode(), reqOpts{})
	if missing.Status != 200 {
		t.Fatalf("missing pool experiments=%d %v", missing.Status, missing.Body)
	}
	for _, raw := range getSlice(missing.Body["groups"]) {
		g := getMap(raw)
		if getNum(g["verified_tasks"]) != 0 || getNum(g["failed_tasks"]) != 0 {
			t.Fatalf("unknown pool should have zero task counts: %v", g)
		}
	}

	// Validation and auth.
	bad := api.request("GET", "/v1/metrics/experiments?"+url.Values{"from": {"bad"}, "to": {to}}.Encode(), reqOpts{})
	if bad.Status != 422 || errorCode(bad) != "VALIDATION_ERROR" {
		t.Fatalf("bad experiments=%d %v", bad.Status, bad.Body)
	}
	sessionReq := api.request("GET", "/v1/metrics/experiments?"+q.Encode(), reqOpts{Token: ctxTok})
	if sessionReq.Status != 403 {
		t.Fatalf("session experiments=%d %v", sessionReq.Status, sessionReq.Body)
	}
}
