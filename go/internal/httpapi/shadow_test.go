package httpapi_test

import "testing"

// shadowFixture creates one pool with a hot context-aware task (priority 55,
// foo.go is hot in the session manifest) and a higher-priority cold task
// (priority 95, bar.go is not in the manifest).
func shadowFixture(t *testing.T, api testAPI, policy string, manifest bool) (token, sid, poolID, hotID, coldID string) {
	t.Helper()
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	bar := api.artifact("repo://shop/bar.go", "v1", map[string]any{"size_tokens": 20000})
	fooID := getStr(getMap(foo["artifact"])["id"])
	barID := getStr(getMap(bar["artifact"])["id"])
	pool := api.pool(nil)
	poolID = getStr(pool["id"])
	hot := api.task(poolID, map[string]any{
		"title": "Hot foo task", "priority": 55, "value": 3,
		"context_needs": []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}},
	})
	cold := api.task(poolID, map[string]any{
		"title": "Cold bar task", "priority": 95, "value": 4,
		"context_needs": []any{map[string]any{"artifact_id": barID, "necessity": "must", "operation": "read"}},
	})
	overrides := map[string]any{}
	if policy != "" {
		overrides["scheduler_policy"] = policy
	}
	if manifest {
		overrides["initial_manifest"] = map[string]any{
			"used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		}
	}
	token, sid, _ = api.session([]string{poolID}, overrides)
	return token, sid, poolID, getStr(hot["id"]), getStr(cold["id"])
}

func TestShadowModeIssuesBaselineButLogsContextRecommendation(t *testing.T) {
	t.Run("shadow", func(t *testing.T) {
		resetDB(t)
		api := testAPI{t}
		token, sid, _, hotID, coldID := shadowFixture(t, api, "shadow", true)

		sessionView := api.request("GET", "/v1/sessions/"+sid, reqOpts{Token: token})
		if sessionView.Status != 200 || getStr(sessionView.Body["scheduler_policy"]) != "shadow" {
			t.Fatalf("shadow session=%d %v", sessionView.Status, sessionView.Body)
		}

		// Shadow issues the baseline winner (cold priority-95 task), not the
		// context-aware recommendation (hot priority-55 task).
		next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "shadow-next-1"})
		if next.Status != 200 || getStr(next.Body["result"]) != "task" {
			t.Fatalf("shadow next=%d %v", next.Status, next.Body)
		}
		if got := getStr(getMap(next.Body["task"])["id"]); got != coldID || got == hotID {
			t.Fatalf("shadow issued task %s, want baseline cold %s", got, coldID)
		}
		if !containsStrSlice(asStringSlice(next.Body["reason_codes"]), "FALLBACK_PRIORITY") {
			t.Fatalf("shadow actual reasons=%v", next.Body["reason_codes"])
		}
		if avail := getSlice(getMap(next.Body["context_delta"])["already_available"]); len(avail) != 0 {
			t.Fatalf("shadow response should carry delta of actual baseline task, got %v", avail)
		}

		dec := api.request("GET", "/v1/decisions/"+getStr(next.Body["decision_id"]), reqOpts{Token: token})
		if dec.Status != 200 || getStr(dec.Body["policy_mode"]) != "shadow" ||
			getStr(dec.Body["selected_task_id"]) != coldID || !getBool(dec.Body["fallback"]) {
			t.Fatalf("shadow decision=%d %v", dec.Status, dec.Body)
		}
		rec := getMap(dec.Body["recommendation"])
		if getStr(rec["task_id"]) != hotID || getBool(rec["fallback"]) ||
			!containsStrSlice(asStringSlice(rec["reason_codes"]), "AFFINITY_HOT") ||
			!containsStrSlice(asStringSlice(rec["reason_codes"]), "LOW_DELTA") {
			t.Fatalf("shadow recommendation=%v", rec)
		}
		if comp := getMap(rec["components"]); getNum(comp["p_success"]) == 0 || getNum(comp["cost_compute_usd"]) == 0 {
			t.Fatalf("shadow recommendation components=%v", rec["components"])
		}
		// The hot task is already in context, so the recommendation needs no new tokens.
		if getNum(rec["estimated_new_context_tokens"]) != 0 {
			t.Fatalf("shadow recommendation new tokens=%v", rec["estimated_new_context_tokens"])
		}
		cands := getSlice(dec.Body["candidates"])
		if len(cands) == 0 || getStr(getMap(cands[0])["task_id"]) != coldID || !getBool(getMap(cands[0])["chosen"]) {
			t.Fatalf("shadow decision candidates=%v", cands)
		}
	})

	t.Run("baseline", func(t *testing.T) {
		resetDB(t)
		api := testAPI{t}
		token, sid, _, hotID, coldID := shadowFixture(t, api, "baseline", true)
		next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "baseline-next-1"})
		if next.Status != 200 || getStr(next.Body["result"]) != "task" {
			t.Fatalf("baseline next=%d %v", next.Status, next.Body)
		}
		if got := getStr(getMap(next.Body["task"])["id"]); got != coldID || got == hotID {
			t.Fatalf("baseline picked %s, want cold %s", got, coldID)
		}
		dec := api.request("GET", "/v1/decisions/"+getStr(next.Body["decision_id"]), reqOpts{Token: token})
		if dec.Status != 200 || getStr(dec.Body["policy_mode"]) != "baseline" {
			t.Fatalf("baseline decision=%d %v", dec.Status, dec.Body)
		}
		if _, hasRec := dec.Body["recommendation"]; hasRec {
			t.Fatalf("baseline decision must not have recommendation: %v", dec.Body)
		}
	})

	t.Run("context", func(t *testing.T) {
		resetDB(t)
		api := testAPI{t}
		token, sid, poolID, hotID, coldID := shadowFixture(t, api, "", true)
		sessionView := api.request("GET", "/v1/sessions/"+sid, reqOpts{Token: token})
		if sessionView.Status != 200 || getStr(sessionView.Body["scheduler_policy"]) != "context" {
			t.Fatalf("default session policy=%v", sessionView.Body["scheduler_policy"])
		}
		next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "context-next-1"})
		if next.Status != 200 || getStr(next.Body["result"]) != "task" {
			t.Fatalf("context next=%d %v", next.Status, next.Body)
		}
		if got := getStr(getMap(next.Body["task"])["id"]); got != hotID || got == coldID {
			t.Fatalf("context picked %s, want hot %s", got, hotID)
		}
		dec := api.request("GET", "/v1/decisions/"+getStr(next.Body["decision_id"]), reqOpts{Token: token})
		if dec.Status != 200 || getStr(dec.Body["policy_mode"]) != "context" {
			t.Fatalf("context decision=%d %v", dec.Status, dec.Body)
		}
		if _, hasRec := dec.Body["recommendation"]; hasRec {
			t.Fatalf("context decision must not have recommendation: %v", dec.Body)
		}

		// Invalid policy is rejected at session creation.
		bad := api.request("POST", "/v1/sessions", reqOpts{Body: map[string]any{
			"agent": map[string]any{
				"key": "test-agent", "name": "bad-policy", "capabilities": []any{"repo:shop", "lang:go", "testing"},
				"provider": "anthropic", "model": "claude-test",
			},
			"pool_ids": []any{poolID}, "scheduler_policy": "canary",
		}})
		if bad.Status != 422 || errorCode(bad) != "VALIDATION_ERROR" {
			t.Fatalf("invalid policy=%d %v", bad.Status, bad.Body)
		}
	})
}

func TestShadowModePeekPreviewUsesBaselineAndLogsRecommendation(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	token, sid, _, hotID, coldID := shadowFixture(t, api, "shadow", true)

	peek := api.request("POST", "/v1/sessions/"+sid+"/peek-next", reqOpts{Token: token, Body: map[string]any{"max_candidates": 2}})
	if peek.Status != 200 || getStr(peek.Body["result"]) != "preview" {
		t.Fatalf("peek=%d %v", peek.Status, peek.Body)
	}
	cands := getSlice(peek.Body["candidates"])
	if len(cands) != 2 || getStr(getMap(getMap(cands[0])["task"])["id"]) != coldID {
		t.Fatalf("shadow preview candidates=%v, want baseline cold first", cands)
	}
	dec := api.request("GET", "/v1/decisions/"+getStr(peek.Body["decision_id"]), reqOpts{Token: token})
	if dec.Status != 200 || getStr(dec.Body["result"]) != "preview" ||
		getStr(dec.Body["policy_mode"]) != "shadow" || getStr(dec.Body["selected_task_id"]) != "" {
		t.Fatalf("preview decision=%d %v", dec.Status, dec.Body)
	}
	rec := getMap(dec.Body["recommendation"])
	if getStr(rec["task_id"]) != hotID {
		t.Fatalf("preview recommendation=%v, want hot %s", rec, hotID)
	}
	// Preview must not create leases.
	for _, id := range []string{hotID, coldID} {
		task := api.request("GET", "/v1/tasks/"+id, reqOpts{})
		if getStr(task.Body["status"]) != "ready" {
			t.Fatalf("task %s status=%v after preview", id, task.Body["status"])
		}
	}
}
