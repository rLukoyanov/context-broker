package httpapi_test

import (
	"math"
	"net/url"
	"testing"
	"time"
)

func TestSavingsSummaryComparesContextAndBaseline(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	poolID := getStr(pool["id"])
	t1 := api.task(poolID, map[string]any{"title": "Context cheap task", "priority": 90, "capabilities": []any{"testing"}})
	t2 := api.task(poolID, map[string]any{"title": "Baseline expensive task", "priority": 80, "capabilities": []any{"testing"}})
	ctxTok, ctxSid, _ := api.session([]string{poolID}, nil)
	baseTok, baseSid, _ := api.session([]string{poolID}, map[string]any{"scheduler_policy": "baseline"})
	// Context: 1000 uncached + 100 output = 1100 tokens, cost $0.0045.
	ctxNext := api.nextTask(ctxTok, ctxSid, nil, map[string]string{"Idempotency-Key": "sav-ctx-1"})
	if ctxNext.Status != 200 || getStr(getMap(ctxNext.Body["task"])["id"]) != getStr(t1["id"]) {
		t.Fatalf("context next=%d %v", ctxNext.Status, ctxNext.Body)
	}
	ctxLease := getMap(ctxNext.Body["lease"])
	ctxComplete := api.request("POST", "/v1/leases/"+getStr(ctxLease["id"])+"/complete", reqOpts{
		Token: ctxTok,
		Body: map[string]any{
			"fencing_token": ctxLease["fencing_token"], "summary": "done", "verification": passedTestsCheck(),
			"usage": map[string]any{"uncached_input_tokens": 1000, "output_tokens": 100},
		},
	})
	if ctxComplete.Status != 200 || getStr(ctxComplete.Body["task_status"]) != "done" {
		t.Fatalf("context complete=%d %v", ctxComplete.Status, ctxComplete.Body)
	}
	// Baseline: 4000 uncached + 400 output = 4400 tokens, cost $0.018.
	baseNext := api.nextTask(baseTok, baseSid, nil, map[string]string{"Idempotency-Key": "sav-base-1"})
	if baseNext.Status != 200 || getStr(getMap(baseNext.Body["task"])["id"]) != getStr(t2["id"]) {
		t.Fatalf("baseline next=%d %v", baseNext.Status, baseNext.Body)
	}
	baseLease := getMap(baseNext.Body["lease"])
	baseComplete := api.request("POST", "/v1/leases/"+getStr(baseLease["id"])+"/complete", reqOpts{
		Token: baseTok,
		Body: map[string]any{
			"fencing_token": baseLease["fencing_token"], "summary": "done", "verification": passedTestsCheck(),
			"usage": map[string]any{"uncached_input_tokens": 4000, "output_tokens": 400},
		},
	})
	if baseComplete.Status != 200 || getStr(baseComplete.Body["task_status"]) != "done" {
		t.Fatalf("baseline complete=%d %v", baseComplete.Status, baseComplete.Body)
	}

	now := time.Now().UTC()
	q := url.Values{
		"from":    {now.Add(-time.Hour).Format(time.RFC3339)},
		"to":      {now.Add(time.Hour).Format(time.RFC3339)},
		"pool_id": {poolID},
	}
	sav := api.request("GET", "/v1/metrics/savings?"+q.Encode(), reqOpts{})
	if sav.Status != 200 || !getBool(sav.Body["available"]) || len(getSlice(sav.Body["reason_codes"])) != 0 {
		t.Fatalf("savings=%d %v", sav.Status, sav.Body)
	}
	treatment := getMap(sav.Body["treatment"])
	control := getMap(sav.Body["control"])
	saved := getMap(sav.Body["saved"])
	if getStr(treatment["policy"]) != "context" || getNum(treatment["verified_tasks"]) != 1 ||
		getNum(treatment["total_tokens"]) != 1100 || getNum(treatment["tokens_per_verified_task"]) != 1100 ||
		math.Abs(getNum(treatment["cost_per_verified_task_usd"])-0.0045) > 1e-9 {
		t.Fatalf("treatment=%v", treatment)
	}
	if getStr(control["policy"]) != "baseline" || getNum(control["verified_tasks"]) != 1 ||
		getNum(control["total_tokens"]) != 4400 || getNum(control["tokens_per_verified_task"]) != 4400 ||
		math.Abs(getNum(control["cost_per_verified_task_usd"])-0.018) > 1e-9 {
		t.Fatalf("control=%v", control)
	}
	if getNum(saved["tokens_per_task"]) != 3300 || getNum(saved["tokens_per_task_pct"]) != 75 ||
		getNum(saved["estimated_total_tokens"]) != 3300 ||
		math.Abs(getNum(saved["cost_per_task_usd"])-0.0135) > 1e-9 ||
		getNum(saved["cost_per_task_pct"]) != 75 ||
		math.Abs(getNum(saved["estimated_total_cost_usd"])-0.0135) > 1e-9 {
		t.Fatalf("saved=%v", saved)
	}

	// Window with no data: unavailable with both reasons.
	emptyQ := url.Values{
		"from": {now.Add(-48 * time.Hour).Format(time.RFC3339)},
		"to":   {now.Add(-24 * time.Hour).Format(time.RFC3339)},
	}
	empty := api.request("GET", "/v1/metrics/savings?"+emptyQ.Encode(), reqOpts{})
	if empty.Status != 200 || getBool(empty.Body["available"]) ||
		!containsStrSlice(asStringSlice(empty.Body["reason_codes"]), "NO_CONTEXT_DATA") ||
		!containsStrSlice(asStringSlice(empty.Body["reason_codes"]), "NO_BASELINE_DATA") ||
		getMap(empty.Body["saved"])["tokens_per_task"] != nil {
		t.Fatalf("empty savings=%d %v", empty.Status, empty.Body)
	}
}

func TestSavingsSummaryUnavailableWithoutBaselineAndValidation(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	poolID := getStr(pool["id"])
	api.task(poolID, map[string]any{"title": "Context only", "priority": 50, "capabilities": []any{"testing"}})
	tok, sid, _ := api.session([]string{poolID}, nil)
	next := api.nextTask(tok, sid, nil, map[string]string{"Idempotency-Key": "sav-only-1"})
	lease := getMap(next.Body["lease"])
	complete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: tok,
		Body: map[string]any{
			"fencing_token": lease["fencing_token"], "summary": "done", "verification": passedTestsCheck(),
			"usage": map[string]any{"uncached_input_tokens": 1000, "output_tokens": 100},
		},
	})
	if complete.Status != 200 {
		t.Fatalf("complete=%d %v", complete.Status, complete.Body)
	}
	now := time.Now().UTC()
	q := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}
	sav := api.request("GET", "/v1/metrics/savings?"+q.Encode(), reqOpts{})
	if sav.Status != 200 || getBool(sav.Body["available"]) ||
		!containsStrSlice(asStringSlice(sav.Body["reason_codes"]), "NO_BASELINE_DATA") ||
		len(getSlice(sav.Body["reason_codes"])) != 1 ||
		getNum(getMap(sav.Body["treatment"])["verified_tasks"]) != 1 ||
		getNum(getMap(sav.Body["control"])["verified_tasks"]) != 0 ||
		getMap(sav.Body["saved"])["tokens_per_task"] != nil ||
		getMap(sav.Body["saved"])["estimated_total_tokens"] != nil {
		t.Fatalf("no-baseline savings=%d %v", sav.Status, sav.Body)
	}
	// Invalid window, invalid pool/type doesn't crash, session token forbidden.
	bad := api.request("GET", "/v1/metrics/savings?from=bad&to=nope", reqOpts{})
	if bad.Status != 422 || errorCode(bad) != "VALIDATION_ERROR" {
		t.Fatalf("bad window=%d %v", bad.Status, bad.Body)
	}
	denied := api.request("GET", "/v1/metrics/savings?"+q.Encode(), reqOpts{Token: tok})
	if denied.Status != 403 {
		t.Fatalf("session savings access=%d %v", denied.Status, denied.Body)
	}
}
