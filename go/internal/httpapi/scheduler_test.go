package httpapi_test

import (
	"testing"
)

func TestSchedulerPrefersHotLowDeltaThenLeaseLimit(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	test := api.artifact("repo://shop/foo_test.go", "v1", map[string]any{"size_tokens": 2100})
	bar := api.artifact("repo://shop/bar.go", "v1", map[string]any{"size_tokens": 20000})
	fooID := getStr(getMap(foo["artifact"])["id"])
	testID := getStr(getMap(test["artifact"])["id"])
	barID := getStr(getMap(bar["artifact"])["id"])

	pool := api.pool(nil)
	cold := api.task(getStr(pool["id"]), map[string]any{
		"title": "Cold unrelated task", "priority": 95, "value": 4,
		"context_needs": []any{map[string]any{"artifact_id": barID, "necessity": "must", "operation": "read"}},
	})
	hot := api.task(getStr(pool["id"]), map[string]any{
		"title": "Hot foo tests", "priority": 55, "value": 3,
		"acceptance_criteria": []any{"go test ./... passes"},
		"context_needs": []any{
			map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"},
			map[string]any{"artifact_id": testID, "necessity": "must", "operation": "edit"},
		},
	})
	token, sid, _ := api.session([]string{getStr(pool["id"])}, map[string]any{
		"initial_manifest": map[string]any{
			"used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.8},
			}},
		},
	})

	next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "next-1"})
	if next.Status != 200 || getStr(next.Body["result"]) != "task" {
		t.Fatalf("next_task failed: %d %v", next.Status, next.Body)
	}
	task := getMap(next.Body["task"])
	if getStr(task["id"]) != getStr(hot["id"]) || getStr(task["id"]) == getStr(cold["id"]) {
		t.Fatalf("chose task %v, want hot %v", task["id"], hot["id"])
	}
	reasons := asStringSlice(next.Body["reason_codes"])
	if !containsStrSlice(reasons, "AFFINITY_HOT") || !containsStrSlice(reasons, "LOW_DELTA") {
		t.Fatalf("reason_codes=%v", reasons)
	}
	delta := getMap(next.Body["context_delta"])
	avail := getSlice(delta["already_available"])
	if len(avail) != 1 {
		t.Fatalf("already_available=%v", avail)
	}
	a0 := getMap(avail[0])
	if getStr(a0["artifact_id"]) != fooID || getStr(a0["version"]) != "v1" || getStr(a0["cache"]) != "hot" {
		t.Fatalf("already_available[0]=%v", a0)
	}
	mustRead := getSlice(delta["must_read"])
	if len(mustRead) != 1 {
		t.Fatalf("must_read=%v", mustRead)
	}
	mr0 := getMap(mustRead[0])
	if getStr(mr0["artifact_id"]) != testID || getStr(mr0["version"]) != "v1" || getNum(mr0["tokens"]) != 2100 {
		t.Fatalf("must_read[0]=%v", mr0)
	}
	dnr := getSlice(delta["do_not_reload"])
	if len(dnr) != 1 || getStr(getMap(dnr[0])["artifact_id"]) != fooID || getStr(getMap(dnr[0])["version"]) != "v1" {
		t.Fatalf("do_not_reload=%v", dnr)
	}
	if getNum(delta["estimated_new_context_tokens"]) != 2100 {
		t.Fatalf("estimated_new_context_tokens=%v", delta["estimated_new_context_tokens"])
	}
	lease := getMap(next.Body["lease"])
	if getNum(lease["attempt"]) != 1 || getNum(lease["fencing_token"]) != 1 {
		t.Fatalf("lease=%v", lease)
	}
	pinned := getSlice(lease["pinned_artifacts"])
	foundFoo, foundTest := false, false
	for _, p := range pinned {
		pm := getMap(p)
		if getStr(pm["artifact_id"]) == fooID && getStr(pm["version"]) == "v1" {
			foundFoo = true
		}
		if getStr(pm["artifact_id"]) == testID && getStr(pm["version"]) == "v1" {
			foundTest = true
		}
	}
	if !foundFoo || !foundTest {
		t.Fatalf("pinned_artifacts=%v", pinned)
	}

	decision := api.request("GET", "/v1/decisions/"+getStr(next.Body["decision_id"]), reqOpts{Token: token})
	if decision.Status != 200 || getStr(decision.Body["result"]) != "leased" ||
		getStr(decision.Body["selected_task_id"]) != getStr(hot["id"]) {
		t.Fatalf("decision=%d %v", decision.Status, decision.Body)
	}
	cands := getSlice(decision.Body["candidates"])
	if len(cands) == 0 || len(cands) > 3 {
		t.Fatalf("candidates len=%d", len(cands))
	}
	c0 := getMap(cands[0])
	if getStr(c0["task_id"]) != getStr(hot["id"]) || getBool(c0["chosen"]) != true || getNum(c0["rank"]) != 1 {
		t.Fatalf("candidates[0]=%v", c0)
	}
	comp := getMap(c0["components"])
	for _, key := range []string{"value", "p_success", "cost_add_usd", "cost_carry_usd", "cost_compute_usd", "cost_rework_usd", "risk_penalty_usd"} {
		if _, ok := comp[key].(float64); !ok {
			t.Fatalf("components.%s missing/not number: %v", key, comp)
		}
	}

	second := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "next-2"})
	if second.Status != 409 || errorCode(second) != "LEASE_LIMIT_REACHED" {
		t.Fatalf("second next_task=%d %v", second.Status, second.Body)
	}
	active := asStringSlice(errorDetails(second)["active_lease_ids"])
	if len(active) != 1 || active[0] != getStr(lease["id"]) {
		t.Fatalf("active_lease_ids=%v", active)
	}
}

func TestSchedulerLocalityGateFallsBackToPriority(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	unrelated := api.artifact("repo://shop/unrelated.go", "v1", map[string]any{"size_tokens": 500})
	bigCold := api.artifact("repo://shop/big.go", "v1", map[string]any{"size_tokens": 5000})
	smallCold := api.artifact("repo://shop/small.go", "v1", map[string]any{"size_tokens": 500})
	unrelatedID := getStr(getMap(unrelated["artifact"])["id"])
	bigID := getStr(getMap(bigCold["artifact"])["id"])
	smallID := getStr(getMap(smallCold["artifact"])["id"])
	pool := api.pool(nil)
	highPriority := api.task(getStr(pool["id"]), map[string]any{
		"title": "High priority, expensive context", "priority": 90, "value": 1,
		"context_needs": []any{map[string]any{"artifact_id": bigID, "necessity": "must", "operation": "read"}},
	})
	highValue := api.task(getStr(pool["id"]), map[string]any{
		"title": "Low priority, cheap context, high value", "priority": 30, "value": 10,
		"context_needs": []any{map[string]any{"artifact_id": smallID, "necessity": "must", "operation": "read"}},
	})
	token, sid, _ := api.session([]string{getStr(pool["id"])}, map[string]any{
		"initial_manifest": map[string]any{
			"used_tokens": 500,
			"entries": []any{map[string]any{
				"artifact_id": unrelatedID, "version": "v1", "state": "in_context", "position": "history",
				"tokens": 500, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	})
	next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "gate-next"})
	if next.Status != 200 || getStr(next.Body["result"]) != "task" {
		t.Fatalf("next_task=%d %v", next.Status, next.Body)
	}
	if got := getStr(getMap(next.Body["task"])["id"]); got != getStr(highPriority["id"]) || got == getStr(highValue["id"]) {
		t.Fatalf("chose %s, want high-priority %s", got, highPriority["id"])
	}
	reasons := asStringSlice(next.Body["reason_codes"])
	if !containsStrSlice(reasons, "FALLBACK_PRIORITY") || !containsStrSlice(reasons, "LOCALITY_GATE_FALLBACK") {
		t.Fatalf("reason_codes=%v", reasons)
	}
	delta := getMap(next.Body["context_delta"])
	if len(getSlice(delta["already_available"])) != 0 {
		t.Fatalf("already_available=%v", delta["already_available"])
	}
	mustRead := getSlice(delta["must_read"])
	if len(mustRead) == 0 || getStr(getMap(mustRead[0])["artifact_id"]) != bigID {
		t.Fatalf("must_read=%v", mustRead)
	}
}

func TestSchedulerLongPollWakesOnTaskCreation(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	token, sid, _ := api.session([]string{getStr(pool["id"])}, nil)

	type result struct{ res apiResponse }
	ch := make(chan result, 1)
	go func() {
		ch <- result{api.nextTask(token, sid, map[string]any{"wait_seconds": 3}, map[string]string{"Idempotency-Key": "next-longpoll"})}
	}()
	sleepMS(300)
	task := api.task(getStr(pool["id"]), map[string]any{"title": "Created while waiting"})
	res := <-ch
	if res.res.Status != 200 || getStr(res.res.Body["result"]) != "task" {
		t.Fatalf("long-poll result=%d %v", res.res.Status, res.res.Body)
	}
	if getStr(getMap(res.res.Body["task"])["id"]) != getStr(task["id"]) {
		t.Fatalf("long-poll picked %v, want %v", getMap(res.res.Body["task"])["id"], task["id"])
	}
	if getStr(getMap(res.res.Body["lease"])["task_id"]) != getStr(task["id"]) {
		t.Fatalf("lease task mismatch")
	}
}

func TestSchedulerWaitTimeoutReturnsNoTask(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	token, sid, _ := api.session([]string{getStr(pool["id"])}, nil)
	res := api.nextTask(token, sid, map[string]any{"wait_seconds": 1}, nil)
	if res.Status != 200 || getStr(res.Body["result"]) != "no_task" {
		t.Fatalf("result=%d %v", res.Status, res.Body)
	}
	reasons := asStringSlice(res.Body["reason_codes"])
	if !containsStrSlice(reasons, "WAIT_TIMEOUT") || !containsStrSlice(reasons, "NO_READY_TASKS") {
		t.Fatalf("reason_codes=%v", reasons)
	}
	retry := getNum(res.Body["retry_after_ms"])
	if retry < 1000 || retry > 60000 {
		t.Fatalf("retry_after_ms=%v", retry)
	}
}

func TestSchedulerSerializesWriteScopesAndReleasesLocks(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(map[string]any{"max_active_leases": 4, "per_session_max_leases": 1})
	t1 := api.task(getStr(pool["id"]), map[string]any{"title": "Write shared 1", "write_scope": []any{"repo://shop/shared.go"}, "priority": 70})
	t2 := api.task(getStr(pool["id"]), map[string]any{"title": "Write shared 2", "write_scope": []any{"repo://shop/shared.go"}, "priority": 60})
	aTok, aSid, _ := api.session([]string{getStr(pool["id"])}, nil)
	bTok, bSid, _ := api.session([]string{getStr(pool["id"])}, nil)

	first := api.nextTask(aTok, aSid, nil, map[string]string{"Idempotency-Key": "a-next-1"})
	if first.Status != 200 || getStr(first.Body["result"]) != "task" {
		t.Fatalf("first=%d %v", first.Status, first.Body)
	}
	firstID := getStr(getMap(first.Body["task"])["id"])
	if firstID != getStr(t1["id"]) && firstID != getStr(t2["id"]) {
		t.Fatalf("unexpected task %s", firstID)
	}
	blocked := api.nextTask(bTok, bSid, nil, map[string]string{"Idempotency-Key": "b-next-1"})
	if blocked.Status != 200 || getStr(blocked.Body["result"]) != "no_task" {
		t.Fatalf("blocked=%d %v", blocked.Status, blocked.Body)
	}
	if !containsStrSlice(asStringSlice(blocked.Body["reason_codes"]), "PATH_LOCKS_BLOCKED") {
		t.Fatalf("blocked reasons=%v", blocked.Body["reason_codes"])
	}
	lease := getMap(first.Body["lease"])
	release := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/release", reqOpts{
		Token: aTok,
		Body: map[string]any{
			"fencing_token": lease["fencing_token"], "reason": "other", "summary": "yielding",
		},
		Headers: map[string]string{"Idempotency-Key": "a-release-1"},
	})
	if release.Status != 200 || getStr(release.Body["lease_status"]) != "released" || getStr(release.Body["task_status"]) != "ready" {
		t.Fatalf("release=%d %v", release.Status, release.Body)
	}
	after := api.nextTask(bTok, bSid, nil, map[string]string{"Idempotency-Key": "b-next-2"})
	if after.Status != 200 || getStr(after.Body["result"]) != "task" {
		t.Fatalf("after release=%d %v", after.Status, after.Body)
	}
	afterID := getStr(getMap(after.Body["task"])["id"])
	if afterID != getStr(t1["id"]) && afterID != getStr(t2["id"]) {
		t.Fatalf("unexpected task after release: %s", afterID)
	}
}

func TestSchedulerMustRefreshOutdatedVersionAndInvalidatesOnCompletion(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	fooV1 := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	fooID := getStr(getMap(fooV1["artifact"])["id"])
	api.artifact("repo://shop/foo.go", "v2", map[string]any{"size_tokens": 1900})
	pool := api.pool(nil)
	task := api.task(getStr(pool["id"]), map[string]any{
		"title":         "Edit foo.go",
		"context_needs": []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "edit"}},
	})
	token, sid, _ := api.session([]string{getStr(pool["id"])}, map[string]any{
		"initial_manifest": map[string]any{
			"used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	})
	next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "stale-next-1"})
	if next.Status != 200 || getStr(next.Body["result"]) != "task" || getStr(getMap(next.Body["task"])["id"]) != getStr(task["id"]) {
		t.Fatalf("next=%d %v", next.Status, next.Body)
	}
	delta := getMap(next.Body["context_delta"])
	if len(getSlice(delta["already_available"])) != 0 || len(getSlice(delta["must_read"])) != 0 {
		t.Fatalf("unexpected delta: %v", delta)
	}
	mr := getSlice(delta["must_refresh"])
	if len(mr) != 1 {
		t.Fatalf("must_refresh=%v", mr)
	}
	m0 := getMap(mr[0])
	if getStr(m0["artifact_id"]) != fooID || getStr(m0["from_version"]) != "v1" || getStr(m0["to_version"]) != "v2" || getNum(m0["tokens"]) != 400 {
		t.Fatalf("must_refresh[0]=%v", m0)
	}
	if getNum(delta["estimated_new_context_tokens"]) != 400 {
		t.Fatalf("estimated_new_context_tokens=%v", delta["estimated_new_context_tokens"])
	}
	lease := getMap(next.Body["lease"])
	pinned := getSlice(lease["pinned_artifacts"])
	if len(pinned) != 1 || getStr(getMap(pinned[0])["artifact_id"]) != fooID || getStr(getMap(pinned[0])["version"]) != "v2" {
		t.Fatalf("pinned=%v", pinned)
	}
	complete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: token,
		Body: map[string]any{
			"fencing_token": lease["fencing_token"], "summary": "edited",
			"verification": map[string]any{"checks": []any{
				map[string]any{"name": "go test ./...", "type": "tests", "status": "passed"},
			}},
		},
		Headers: map[string]string{"Idempotency-Key": "stale-complete-1"},
	})
	if complete.Status != 200 || getStr(complete.Body["task_status"]) != "done" {
		t.Fatalf("complete=%d %v", complete.Status, complete.Body)
	}
	manifest := api.request("GET", "/v1/sessions/"+sid+"/context-manifest", reqOpts{Token: token})
	if manifest.Status != 200 || getNum(manifest.Body["revision"]) != 2 {
		t.Fatalf("manifest=%d %v", manifest.Status, manifest.Body)
	}
	entries := getSlice(manifest.Body["entries"])
	if len(entries) != 1 {
		t.Fatalf("entries=%v", entries)
	}
	e0 := getMap(entries[0])
	cache := getMap(e0["cache"])
	if getStr(e0["artifact_id"]) != fooID || getStr(e0["version"]) != "v1" || getStr(e0["state"]) != "unknown" ||
		getStr(cache["state"]) != "cold" || getNum(cache["confidence"]) != 0 {
		t.Fatalf("entry=%v", e0)
	}
}
