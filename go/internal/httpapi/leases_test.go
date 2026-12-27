package httpapi_test

import (
	"context"
	"testing"
)

type hotSeed struct {
	foo   map[string]any
	pool  map[string]any
	task  map[string]any
	token string
	sid   string
}

func seedHot(t *testing.T, poolOverrides, taskOverrides, sessionOverrides map[string]any) hotSeed {
	t.Helper()
	api := testAPI{t}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	pool := api.pool(poolOverrides)
	taskBody := map[string]any{
		"title": "Task for lease tests", "priority": 70, "value": 3,
		"context_needs": []any{map[string]any{"artifact_id": getStr(getMap(foo["artifact"])["id"]), "necessity": "must", "operation": "read"}},
		"verification":  map[string]any{"mode": "evidence", "required_evidence": []any{"tests"}},
	}
	for k, v := range taskOverrides {
		taskBody[k] = v
	}
	task := api.task(getStr(pool["id"]), taskBody)
	sessionBody := map[string]any{
		"initial_manifest": map[string]any{
			"used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": getStr(getMap(foo["artifact"])["id"]), "version": "v1", "state": "in_context",
				"position": "prefix", "tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	}
	for k, v := range sessionOverrides {
		sessionBody[k] = v
	}
	token, sid, _ := api.session([]string{getStr(pool["id"])}, sessionBody)
	return hotSeed{foo: foo, pool: pool, task: task, token: token, sid: sid}
}

func passedTestsCheck() map[string]any {
	return map[string]any{"checks": []any{map[string]any{"name": "go test ./...", "type": "tests", "status": "passed"}}}
}

func TestLeaseIdempotencyEvidenceAndReplay(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, nil, nil, nil)
	first := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "idem-next-1"})
	if first.Status != 200 || getStr(first.Body["result"]) != "task" || getStr(getMap(first.Body["task"])["id"]) != getStr(s.task["id"]) {
		t.Fatalf("first=%d %v", first.Status, first.Body)
	}
	replayNext := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "idem-next-1"})
	jsonEqual(t, replayNext.Body, first.Body)

	concurrent := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "idem-next-2"})
	if concurrent.Status != 409 || errorCode(concurrent) != "LEASE_LIMIT_REACHED" {
		t.Fatalf("concurrent=%d %v", concurrent.Status, concurrent.Body)
	}
	lease := getMap(first.Body["lease"])
	completeBody := map[string]any{
		"fencing_token": lease["fencing_token"],
		"summary":       "tests written",
		"verification":  passedTestsCheck(),
		"usage": map[string]any{
			"uncached_input_tokens": 1200, "cache_read_input_tokens": 48200,
			"cache_write_input_tokens": 2100, "output_tokens": 3400,
		},
	}
	missing := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: s.token, Body: map[string]any{"fencing_token": lease["fencing_token"], "summary": "no evidence"},
		Headers: map[string]string{"Idempotency-Key": "idem-complete-missing"},
	})
	if missing.Status != 422 || errorCode(missing) != "VERIFICATION_NOT_SATISFIED" {
		t.Fatalf("missing=%d %v", missing.Status, missing.Body)
	}
	missingList := asStringSlice(errorDetails(missing)["missing_evidence"])
	if len(missingList) != 1 || missingList[0] != "tests" {
		t.Fatalf("missing_evidence=%v", missingList)
	}
	stillActive := api.request("GET", "/v1/leases/"+getStr(lease["id"]), reqOpts{Token: s.token})
	if getStr(stillActive.Body["status"]) != "active" {
		t.Fatalf("lease should remain active: %v", stillActive.Body)
	}

	complete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: s.token, Body: completeBody, Headers: map[string]string{"Idempotency-Key": "idem-complete-1"},
	})
	if complete.Status != 200 {
		t.Fatalf("complete=%d %v", complete.Status, complete.Body)
	}
	if getBool(complete.Body["accepted"]) != true || getStr(complete.Body["task_id"]) != getStr(s.task["id"]) ||
		getStr(complete.Body["lease_id"]) != getStr(lease["id"]) || getStr(complete.Body["lease_status"]) != "completed" ||
		getStr(complete.Body["task_status"]) != "done" || complete.Body["verification_id"] != nil {
		t.Fatalf("complete body=%v", complete.Body)
	}
	if reasons := asStringSlice(complete.Body["reason_codes"]); len(reasons) != 1 || reasons[0] != "EVIDENCE_SATISFIED" {
		t.Fatalf("reason_codes=%v", reasons)
	}
	replayComplete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: s.token, Body: completeBody, Headers: map[string]string{"Idempotency-Key": "idem-complete-1"},
	})
	jsonEqual(t, replayComplete.Body, complete.Body)

	differentKey := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: s.token, Body: completeBody, Headers: map[string]string{"Idempotency-Key": "idem-complete-2"},
	})
	if differentKey.Status != 409 || errorCode(differentKey) != "LEASE_NOT_ACTIVE" {
		t.Fatalf("differentKey=%d %v", differentKey.Status, differentKey.Body)
	}
	taskRes := api.request("GET", "/v1/tasks/"+getStr(s.task["id"]), reqOpts{})
	if getStr(taskRes.Body["status"]) != "done" || getNum(taskRes.Body["attempts_started"]) != 1 || getNum(taskRes.Body["failures"]) != 0 {
		t.Fatalf("task=%v", taskRes.Body)
	}
}

func TestHeartbeatCapsAtMaxExpires(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, map[string]any{"lease_ttl_seconds": 2, "lease_max_seconds": 3}, nil, nil)
	next := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "hb-next"})
	lease := getMap(next.Body["lease"])
	heartbeat := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/heartbeat", reqOpts{
		Token:   s.token,
		Body:    map[string]any{"fencing_token": lease["fencing_token"], "extend_seconds": 100},
		Headers: map[string]string{"Idempotency-Key": "hb-1"},
	})
	if heartbeat.Status != 200 || getNum(heartbeat.Body["fencing_token"]) != getNum(lease["fencing_token"]) {
		t.Fatalf("heartbeat=%d %v", heartbeat.Status, heartbeat.Body)
	}
	if getStr(heartbeat.Body["expires_at"]) != getStr(heartbeat.Body["max_expires_at"]) {
		t.Fatalf("expires_at=%v max_expires_at=%v", heartbeat.Body["expires_at"], heartbeat.Body["max_expires_at"])
	}
	badFence := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/heartbeat", reqOpts{
		Token: s.token,
		Body:  map[string]any{"fencing_token": getNum(lease["fencing_token"]) + 1, "extend_seconds": 1},
	})
	if badFence.Status != 409 || errorCode(badFence) != "FENCING_TOKEN_MISMATCH" {
		t.Fatalf("badFence=%d %v", badFence.Status, badFence.Body)
	}
}

func TestSweeperExpiresLeaseAndFencesNextAttempt(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, map[string]any{"lease_ttl_seconds": 1, "lease_max_seconds": 2}, nil, nil)
	first := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "exp-next-1"})
	oldLease := getMap(first.Body["lease"])
	sleepMS(1150)
	swept, err := testSvc.ExpireDueLeases(context.Background())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if swept < 1 {
		t.Fatalf("swept=%d, want >= 1", swept)
	}
	oldRes := api.request("GET", "/v1/leases/"+getStr(oldLease["id"]), reqOpts{Token: s.token})
	if getStr(oldRes.Body["status"]) != "expired" {
		t.Fatalf("old lease status=%v", oldRes.Body["status"])
	}
	taskAfter := api.request("GET", "/v1/tasks/"+getStr(s.task["id"]), reqOpts{})
	if getStr(taskAfter.Body["status"]) != "ready" || getNum(taskAfter.Body["failures"]) != 1 {
		t.Fatalf("task after expiry=%v", taskAfter.Body)
	}
	late := api.request("POST", "/v1/leases/"+getStr(oldLease["id"])+"/complete", reqOpts{
		Token: s.token,
		Body:  map[string]any{"fencing_token": oldLease["fencing_token"], "summary": "too late", "verification": passedTestsCheck()},
	})
	if late.Status != 409 || errorCode(late) != "LEASE_EXPIRED" {
		t.Fatalf("late complete=%d %v", late.Status, late.Body)
	}
	second := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "exp-next-2"})
	if second.Status != 200 || getStr(second.Body["result"]) != "task" {
		t.Fatalf("second=%d %v", second.Status, second.Body)
	}
	lease2 := getMap(second.Body["lease"])
	if getNum(lease2["attempt"]) != 2 || getNum(lease2["fencing_token"]) <= getNum(oldLease["fencing_token"]) {
		t.Fatalf("lease2=%v", lease2)
	}
	oldFence := api.request("POST", "/v1/leases/"+getStr(oldLease["id"])+"/complete", reqOpts{
		Token: s.token,
		Body:  map[string]any{"fencing_token": oldLease["fencing_token"], "summary": "old fence", "verification": passedTestsCheck()},
	})
	if oldFence.Status != 409 || errorCode(oldFence) != "LEASE_EXPIRED" {
		t.Fatalf("oldFence=%d %v", oldFence.Status, oldFence.Body)
	}
	newComplete := api.request("POST", "/v1/leases/"+getStr(lease2["id"])+"/complete", reqOpts{
		Token: s.token,
		Body:  map[string]any{"fencing_token": lease2["fencing_token"], "summary": "done on retry", "verification": passedTestsCheck()},
	})
	if newComplete.Status != 200 || getStr(newComplete.Body["task_status"]) != "done" {
		t.Fatalf("newComplete=%d %v", newComplete.Status, newComplete.Body)
	}
}

func TestFailRetriesMechanicalSameSessionAndAvoidsAfterApproach(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, map[string]any{"per_session_max_leases": 1, "max_active_leases": 3}, nil, nil)
	aNext := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "fail-next-1"})
	lease1 := getMap(aNext.Body["lease"])
	fail1 := api.request("POST", "/v1/leases/"+getStr(lease1["id"])+"/fail", reqOpts{
		Token: s.token,
		Body: map[string]any{
			"fencing_token": lease1["fencing_token"], "failure_class": "mechanical",
			"summary": "lint error", "retry_requested": true,
		},
		Headers: map[string]string{"Idempotency-Key": "fail-1"},
	})
	if fail1.Status != 200 || getStr(fail1.Body["task_status"]) != "ready" || getStr(fail1.Body["lease_status"]) != "failed" ||
		getNum(fail1.Body["failures"]) != 1 || getBool(fail1.Body["retry_scheduled"]) != true {
		t.Fatalf("fail1=%d %v", fail1.Status, fail1.Body)
	}
	if r := asStringSlice(fail1.Body["reason_codes"]); len(r) != 1 || r[0] != "RETRY_SAME_SESSION" {
		t.Fatalf("fail1 reasons=%v", r)
	}
	aRetry := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "fail-next-2"})
	if getStr(aRetry.Body["result"]) != "task" || getStr(getMap(aRetry.Body["task"])["id"]) != getStr(s.task["id"]) {
		t.Fatalf("aRetry=%v", aRetry.Body)
	}
	lease2 := getMap(aRetry.Body["lease"])
	if getNum(lease2["attempt"]) != 2 {
		t.Fatalf("attempt=%v", lease2["attempt"])
	}
	fail2 := api.request("POST", "/v1/leases/"+getStr(lease2["id"])+"/fail", reqOpts{
		Token: s.token,
		Body:  map[string]any{"fencing_token": lease2["fencing_token"], "failure_class": "approach", "summary": "wrong approach"},
	})
	if fail2.Status != 200 || getStr(fail2.Body["task_status"]) != "ready" {
		t.Fatalf("fail2=%d %v", fail2.Status, fail2.Body)
	}
	if r := asStringSlice(fail2.Body["reason_codes"]); len(r) != 1 || r[0] != "RETRY_OTHER_SESSION" {
		t.Fatalf("fail2 reasons=%v", r)
	}

	bTok, bSid, _ := api.session([]string{getStr(s.pool["id"])}, nil)
	bNext := api.nextTask(bTok, bSid, nil, map[string]string{"Idempotency-Key": "b-next-1"})
	if getStr(bNext.Body["result"]) != "task" || getStr(getMap(bNext.Body["task"])["id"]) != getStr(s.task["id"]) || getNum(getMap(bNext.Body["lease"])["attempt"]) != 3 {
		t.Fatalf("bNext=%v", bNext.Body)
	}
	lease3 := getMap(bNext.Body["lease"])
	fail3 := api.request("POST", "/v1/leases/"+getStr(lease3["id"])+"/fail", reqOpts{
		Token: bTok,
		Body:  map[string]any{"fencing_token": lease3["fencing_token"], "failure_class": "approach", "summary": "third failure"},
	})
	if fail3.Status != 200 || getStr(fail3.Body["task_status"]) != "failed" || getNum(fail3.Body["failures"]) != 3 {
		t.Fatalf("fail3=%d %v", fail3.Status, fail3.Body)
	}
	if r := asStringSlice(fail3.Body["reason_codes"]); len(r) != 1 || r[0] != "MAX_FAILURES_REACHED" {
		t.Fatalf("fail3 reasons=%v", r)
	}
	taskRes := api.request("GET", "/v1/tasks/"+getStr(s.task["id"]), reqOpts{})
	if getStr(taskRes.Body["status"]) != "failed" {
		t.Fatalf("task=%v", taskRes.Body)
	}
}

func TestReleaseDoesNotCountAsFailureAndFailsAfterTooMany(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, map[string]any{"max_releases_per_task": 1}, nil, nil)
	next := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "rel-next-1"})
	lease1 := getMap(next.Body["lease"])
	release := api.request("POST", "/v1/leases/"+getStr(lease1["id"])+"/release", reqOpts{
		Token: s.token,
		Body:  map[string]any{"fencing_token": lease1["fencing_token"], "reason": "budget", "summary": "out of budget"},
	})
	if release.Status != 200 || getStr(release.Body["lease_status"]) != "released" || getStr(release.Body["task_status"]) != "ready" ||
		getNum(release.Body["releases"]) != 1 {
		t.Fatalf("release=%d %v", release.Status, release.Body)
	}
	if r := asStringSlice(release.Body["reason_codes"]); len(r) != 1 || r[0] != "RELEASED" {
		t.Fatalf("release reasons=%v", r)
	}
	mid := api.request("GET", "/v1/tasks/"+getStr(s.task["id"]), reqOpts{})
	if getNum(mid.Body["failures"]) != 0 {
		t.Fatalf("failures=%v", mid.Body["failures"])
	}
	next2 := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "rel-next-2"})
	lease2 := getMap(next2.Body["lease"])
	release2 := api.request("POST", "/v1/leases/"+getStr(lease2["id"])+"/release", reqOpts{
		Token: s.token,
		Body:  map[string]any{"fencing_token": lease2["fencing_token"], "reason": "other"},
	})
	if release2.Status != 200 || getStr(release2.Body["task_status"]) != "failed" {
		t.Fatalf("release2=%d %v", release2.Status, release2.Body)
	}
	if r := asStringSlice(release2.Body["reason_codes"]); len(r) != 1 || r[0] != "TOO_MANY_RELEASES" {
		t.Fatalf("release2 reasons=%v", r)
	}
}

func TestExternalVerificationFlow(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	foo := api.artifact("repo://shop/ext.go", "v1", map[string]any{"size_tokens": 500})
	fooID := getStr(getMap(foo["artifact"])["id"])
	pool := api.pool(map[string]any{"per_session_max_leases": 1, "max_active_leases": 3, "default_max_failures": 2})
	externalTask := api.task(getStr(pool["id"]), map[string]any{
		"title":         "External verify",
		"context_needs": []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}},
		"verification":  map[string]any{"mode": "external", "required_evidence": []any{}},
	})
	api.task(getStr(pool["id"]), map[string]any{"title": "Other task after submit", "priority": 10})
	token, sid, _ := api.session([]string{getStr(pool["id"])}, nil)

	first := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "ext-next-1"})
	if getStr(getMap(first.Body["task"])["id"]) != getStr(externalTask["id"]) {
		t.Fatalf("first task=%v", first.Body["task"])
	}
	lease1 := getMap(first.Body["lease"])
	submitted := api.request("POST", "/v1/leases/"+getStr(lease1["id"])+"/complete", reqOpts{
		Token:   token,
		Body:    map[string]any{"fencing_token": lease1["fencing_token"], "summary": "implemented; CI pending"},
		Headers: map[string]string{"Idempotency-Key": "ext-complete-1"},
	})
	if submitted.Status != 200 || getStr(submitted.Body["lease_status"]) != "submitted" ||
		getStr(submitted.Body["task_status"]) != "verification_pending" || getStr(submitted.Body["verification_id"]) == "" {
		t.Fatalf("submitted=%d %v", submitted.Status, submitted.Body)
	}

	second := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "ext-next-2"})
	if second.Status != 200 || getStr(second.Body["result"]) != "task" {
		t.Fatalf("second=%d %v", second.Status, second.Body)
	}
	lease2 := getMap(second.Body["lease"])

	pass := api.request("POST", "/v1/tasks/"+getStr(externalTask["id"])+"/verifications", reqOpts{
		Body: map[string]any{"status": "passed", "summary": "CI green", "evidence_refs": []any{"ci://run/1"}},
	})
	if pass.Status != 200 || getStr(pass.Body["task_status"]) != "done" || getStr(pass.Body["lease_status"]) != "completed" ||
		getStr(pass.Body["lease_id"]) != getStr(lease1["id"]) || getStr(pass.Body["status"]) != "passed" {
		t.Fatalf("pass=%d %v", pass.Status, pass.Body)
	}
	again := api.request("POST", "/v1/tasks/"+getStr(externalTask["id"])+"/verifications", reqOpts{
		Body: map[string]any{"status": "passed", "summary": "duplicate"},
	})
	if again.Status != 409 || errorCode(again) != "VERIFICATION_NOT_PENDING" {
		t.Fatalf("again=%d %v", again.Status, again.Body)
	}

	submit2Missing := api.request("POST", "/v1/leases/"+getStr(lease2["id"])+"/complete", reqOpts{
		Token: token, Body: map[string]any{"fencing_token": lease2["fencing_token"], "summary": "done"},
	})
	if submit2Missing.Status != 422 {
		t.Fatalf("second task without evidence should be rejected: %d %v", submit2Missing.Status, submit2Missing.Body)
	}
	otherDone := api.request("POST", "/v1/leases/"+getStr(lease2["id"])+"/complete", reqOpts{
		Token: token,
		Body:  map[string]any{"fencing_token": lease2["fencing_token"], "summary": "done with evidence", "verification": passedTestsCheck()},
	})
	if otherDone.Status != 200 || getStr(otherDone.Body["task_status"]) != "done" {
		t.Fatalf("otherDone=%d %v", otherDone.Status, otherDone.Body)
	}

	failTask := api.task(getStr(pool["id"]), map[string]any{
		"title":         "External verify fails",
		"context_needs": []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}},
		"verification":  map[string]any{"mode": "external", "required_evidence": []any{}},
	})
	third := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "ext-next-3"})
	if getStr(getMap(third.Body["task"])["id"]) != getStr(failTask["id"]) {
		t.Fatalf("third task=%v", third.Body["task"])
	}
	lease3 := getMap(third.Body["lease"])
	submit3 := api.request("POST", "/v1/leases/"+getStr(lease3["id"])+"/complete", reqOpts{
		Token: token, Body: map[string]any{"fencing_token": lease3["fencing_token"], "summary": "maybe wrong"},
	})
	if getStr(submit3.Body["task_status"]) != "verification_pending" {
		t.Fatalf("submit3=%v", submit3.Body)
	}
	failed := api.request("POST", "/v1/tasks/"+getStr(failTask["id"])+"/verifications", reqOpts{
		Body: map[string]any{"status": "failed", "summary": "CI red"},
	})
	if failed.Status != 200 || getStr(failed.Body["task_status"]) != "ready" || getStr(failed.Body["lease_status"]) != "failed" || getNum(failed.Body["failures"]) != 1 {
		t.Fatalf("failed=%d %v", failed.Status, failed.Body)
	}
	if r := asStringSlice(failed.Body["reason_codes"]); len(r) != 1 || r[0] != "VERIFICATION_FAILED" {
		t.Fatalf("failed reasons=%v", r)
	}
	retry := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "ext-next-4"})
	if getStr(getMap(retry.Body["task"])["id"]) != getStr(failTask["id"]) || getNum(getMap(retry.Body["lease"])["attempt"]) != 2 {
		t.Fatalf("retry=%v", retry.Body)
	}
	lease4 := getMap(retry.Body["lease"])
	submit4 := api.request("POST", "/v1/leases/"+getStr(lease4["id"])+"/complete", reqOpts{
		Token: token, Body: map[string]any{"fencing_token": lease4["fencing_token"], "summary": "second try"},
	})
	if getStr(submit4.Body["task_status"]) != "verification_pending" {
		t.Fatalf("submit4=%v", submit4.Body)
	}
	failed2 := api.request("POST", "/v1/tasks/"+getStr(failTask["id"])+"/verifications", reqOpts{
		Body: map[string]any{"status": "failed", "summary": "CI red again"},
	})
	if getStr(failed2.Body["task_status"]) != "failed" || getNum(failed2.Body["failures"]) != 2 {
		t.Fatalf("failed2=%v", failed2.Body)
	}
}
