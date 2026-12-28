package httpapi_test

import "testing"

func TestExperimentAutoAssignmentAndStatus(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	poolID := getStr(pool["id"])

	status := api.request("GET", "/v1/experiments/status", reqOpts{})
	if status.Status != 200 || !getBool(status.Body["enabled"]) ||
		getStr(status.Body["control_policy"]) != "baseline" || getStr(status.Body["treatment_policy"]) != "context" ||
		getNum(status.Body["treatment_share"]) != 0.5 || getNum(status.Body["window_hours"]) != 24 ||
		!getBool(status.Body["allowed"]) || getStr(status.Body["status"]) != "collecting" ||
		len(getSlice(status.Body["breached"])) != 0 {
		t.Fatalf("initial experiment status=%d %v", status.Status, status.Body)
	}
	assignments := getMap(status.Body["assignments"])
	for _, key := range []string{"explicit", "auto_treatment", "auto_control", "auto_guardrail"} {
		if getNum(assignments[key]) != 0 {
			t.Fatalf("initial assignments=%v", assignments)
		}
	}

	// Auto assignment is deterministic per session id bucket: with a 50/50
	// split both groups should appear quickly; each auto session gets the
	// policy of its bucket and assignment_source accordingly.
	seenTreatment, seenControl := false, false
	autoCount := 0
	for i := 0; i < 30 && !(seenTreatment && seenControl); i++ {
		body := experimentSessionBody(poolID, "auto")
		res := api.request("POST", "/v1/sessions", reqOpts{Body: body})
		if res.Status != 201 {
			t.Fatalf("auto session=%d %v", res.Status, res.Body)
		}
		sess := getMap(res.Body["session"])
		autoCount++
		switch getStr(sess["assignment_source"]) {
		case "auto_treatment":
			if getStr(sess["scheduler_policy"]) != "context" {
				t.Fatalf("treatment session policy=%v", sess)
			}
			seenTreatment = true
		case "auto_control":
			if getStr(sess["scheduler_policy"]) != "baseline" {
				t.Fatalf("control session policy=%v", sess)
			}
			seenControl = true
		default:
			t.Fatalf("unexpected assignment_source in collecting phase: %v", sess)
		}
	}
	if !seenTreatment || !seenControl {
		t.Fatalf("expected both auto buckets, got treatment=%v control=%v", seenTreatment, seenControl)
	}

	// Explicit policy stays explicit and is never rewritten by the experiment.
	explicitTok, explicitSid, _ := api.session([]string{poolID}, map[string]any{"scheduler_policy": "shadow"})
	explicit := api.request("GET", "/v1/sessions/"+explicitSid, reqOpts{Token: explicitTok})
	if getStr(explicit.Body["scheduler_policy"]) != "shadow" || getStr(explicit.Body["assignment_source"]) != "explicit" {
		t.Fatalf("explicit session=%v", explicit.Body)
	}

	status = api.request("GET", "/v1/experiments/status", reqOpts{})
	assignments = getMap(status.Body["assignments"])
	if getNum(assignments["explicit"]) != 1 || getNum(assignments["auto_guardrail"]) != 0 ||
		getNum(assignments["auto_treatment"])+getNum(assignments["auto_control"]) != float64(autoCount) {
		t.Fatalf("assignments after auto sessions=%v (autoCount=%d)", assignments, autoCount)
	}
	if getStr(status.Body["status"]) != "collecting" || !getBool(status.Body["allowed"]) {
		t.Fatalf("status while collecting=%v", status.Body)
	}
	if sessionReq := api.request("GET", "/v1/experiments/status", reqOpts{Token: explicitTok}); sessionReq.Status != 403 {
		t.Fatalf("session status access=%d", sessionReq.Status)
	}
}

func TestExperimentGuardrailsBlockTreatment(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	poolID := getStr(pool["id"])
	for i := 0; i < 4; i++ {
		api.task(poolID, map[string]any{"title": "Guardrail task", "priority": 50 - i, "capabilities": []any{"testing"}})
	}
	cheapUsage := map[string]any{"uncached_input_tokens": 1000, "output_tokens": 100}      // $0.0045
	expensiveUsage := map[string]any{"uncached_input_tokens": 2000, "output_tokens": 1000} // $0.021

	completeNext := func(token, sid, key string, usage map[string]any) {
		t.Helper()
		next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": key})
		if next.Status != 200 || getStr(next.Body["result"]) != "task" {
			t.Fatalf("next %s=%d %v", key, next.Status, next.Body)
		}
		lease := getMap(next.Body["lease"])
		res := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
			Token: token,
			Body: map[string]any{
				"fencing_token": lease["fencing_token"], "summary": "done", "verification": passedTestsCheck(), "usage": usage,
			},
		})
		if res.Status != 200 || getStr(res.Body["task_status"]) != "done" {
			t.Fatalf("complete %s=%d %v", key, res.Status, res.Body)
		}
	}

	// Control (baseline): 2 verified tasks with low CVT ($0.0045).
	baseTok, baseSid, _ := api.session([]string{poolID}, map[string]any{"scheduler_policy": "baseline"})
	completeNext(baseTok, baseSid, "guard-base-1", cheapUsage)
	completeNext(baseTok, baseSid, "guard-base-2", cheapUsage)
	// Treatment (context): 2 verified tasks with high CVT ($0.021) -> ratio 4.67 > 1.0.
	ctxTok, ctxSid, _ := api.session([]string{poolID}, map[string]any{"scheduler_policy": "context"})
	completeNext(ctxTok, ctxSid, "guard-ctx-1", expensiveUsage)
	completeNext(ctxTok, ctxSid, "guard-ctx-2", expensiveUsage)

	status := api.request("GET", "/v1/experiments/status", reqOpts{})
	if status.Status != 200 || getBool(status.Body["allowed"]) || getStr(status.Body["status"]) != "guardrail_breached" {
		t.Fatalf("breached status=%d %v", status.Status, status.Body)
	}
	breached := asStringSlice(status.Body["breached"])
	if !containsStrSlice(breached, "max_cvt_ratio") {
		t.Fatalf("breached=%v, want max_cvt_ratio", breached)
	}
	var cvCheck map[string]any
	for _, raw := range getSlice(status.Body["checks"]) {
		c := getMap(raw)
		if getStr(c["name"]) == "max_cvt_ratio" {
			cvCheck = c
		}
	}
	if cvCheck == nil || getBool(cvCheck["passed"]) || getNum(cvCheck["value"]) < 4.66 || getNum(cvCheck["value"]) > 4.67 ||
		getNum(cvCheck["threshold"]) != 1.0 {
		t.Fatalf("cvt guardrail check=%v", cvCheck)
	}
	metrics := getMap(status.Body["metrics"])
	if getNum(getMap(metrics["treatment"])["cost_per_verified_task_usd"]) != 0.021 ||
		getNum(getMap(metrics["control"])["cost_per_verified_task_usd"]) != 0.0045 {
		t.Fatalf("guardrail metrics=%v", metrics)
	}

	// New auto sessions must never enter treatment while the guardrail is breached.
	seenGuardrail, seenControl := false, false
	for i := 0; i < 20; i++ {
		res := api.request("POST", "/v1/sessions", reqOpts{Body: experimentSessionBody(poolID, "auto")})
		if res.Status != 201 {
			t.Fatalf("auto session after breach=%d %v", res.Status, res.Body)
		}
		sess := getMap(res.Body["session"])
		if getStr(sess["scheduler_policy"]) != "baseline" {
			t.Fatalf("breached guardrail allowed treatment policy: %v", sess)
		}
		switch getStr(sess["assignment_source"]) {
		case "auto_control":
			seenControl = true
		case "auto_guardrail":
			seenGuardrail = true
		default:
			t.Fatalf("unexpected assignment_source after breach: %v", sess)
		}
	}
	if !seenGuardrail || !seenControl {
		t.Fatalf("expected auto_guardrail and auto_control assignments, got guardrail=%v control=%v", seenGuardrail, seenControl)
	}
	finalStatus := api.request("GET", "/v1/experiments/status", reqOpts{})
	finalAssignments := getMap(finalStatus.Body["assignments"])
	if getNum(finalAssignments["auto_treatment"]) != 0 || getNum(finalAssignments["auto_guardrail"]) == 0 {
		t.Fatalf("final assignments=%v", finalAssignments)
	}
	if getNum(finalAssignments["explicit"]) != 2 {
		t.Fatalf("explicit assignments=%v, want 2 explicit sessions", finalAssignments)
	}
}

func experimentSessionBody(poolID, policy string) map[string]any {
	return map[string]any{
		"agent": map[string]any{
			"key": "test-agent", "name": "experiment-agent", "capabilities": []any{"repo:shop", "lang:go", "testing"},
			"provider": "anthropic", "model": "claude-test",
		},
		"pool_ids": []any{poolID}, "acl_subjects": []any{"team:backend"},
		"context_window_tokens": 100000, "reserved_output_tokens": 8000, "telemetry_mode": "snapshot",
		"budget": map[string]any{"limit_usd": 10, "hard_limit": true}, "scheduler_policy": policy,
	}
}
