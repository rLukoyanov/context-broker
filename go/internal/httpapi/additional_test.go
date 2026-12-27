package httpapi_test

import (
	"bytes"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestIdempotencyConflictAndKeyMismatch(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, nil, nil, nil)
	first := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "conf-1"})
	if first.Status != 200 || getStr(first.Body["result"]) != "task" {
		t.Fatalf("first=%d %v", first.Status, first.Body)
	}
	conflict := api.nextTask(s.token, s.sid, map[string]any{"wait_seconds": 1}, map[string]string{"Idempotency-Key": "conf-1"})
	if conflict.Status != 409 || errorCode(conflict) != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("next conflict=%d %v", conflict.Status, conflict.Body)
	}
	mismatch := api.request("POST", "/v1/sessions/"+s.sid+"/next-task", reqOpts{
		Token:   s.token,
		Body:    map[string]any{"wait_seconds": 0, "request_id": "body-key"},
		Headers: map[string]string{"Idempotency-Key": "header-key"},
	})
	if mismatch.Status != 400 || errorCode(mismatch) != "INVALID_REQUEST" {
		t.Fatalf("mismatch=%d %v", mismatch.Status, mismatch.Body)
	}

	lease := getMap(first.Body["lease"])
	completeBody := map[string]any{
		"fencing_token": lease["fencing_token"], "summary": "done", "verification": passedTestsCheck(),
	}
	complete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: s.token, Body: completeBody, Headers: map[string]string{"Idempotency-Key": "comp-1"},
	})
	if complete.Status != 200 {
		t.Fatalf("complete=%d %v", complete.Status, complete.Body)
	}
	completeConflict := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token:   s.token,
		Body:    map[string]any{"fencing_token": lease["fencing_token"], "summary": "different", "verification": passedTestsCheck()},
		Headers: map[string]string{"Idempotency-Key": "comp-1"},
	})
	if completeConflict.Status != 409 || errorCode(completeConflict) != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("complete conflict=%d %v", completeConflict.Status, completeConflict.Body)
	}
}

func TestCancelTaskRevokesLease(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, nil, nil, nil)
	next := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "cancel-next"})
	lease := getMap(next.Body["lease"])
	taskID := getStr(s.task["id"])
	cancel := api.request("POST", "/v1/tasks/"+taskID+"/cancel", reqOpts{
		Body: map[string]any{"reason": "no longer needed"},
	})
	if cancel.Status != 200 || getStr(cancel.Body["status"]) != "cancelled" {
		t.Fatalf("cancel=%d %v", cancel.Status, cancel.Body)
	}
	leaseRes := api.request("GET", "/v1/leases/"+getStr(lease["id"]), reqOpts{Token: s.token})
	if getStr(leaseRes.Body["status"]) != "revoked" {
		t.Fatalf("lease after cancel=%v", leaseRes.Body)
	}
	again := api.request("POST", "/v1/tasks/"+taskID+"/cancel", reqOpts{Body: map[string]any{}})
	if again.Status != 409 || errorCode(again) != "TASK_NOT_CANCELLABLE" {
		t.Fatalf("cancel again=%d %v", again.Status, again.Body)
	}
	none := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "cancel-next-2"})
	if getStr(none.Body["result"]) != "no_task" || !containsStrSlice(asStringSlice(none.Body["reason_codes"]), "NO_READY_TASKS") {
		t.Fatalf("next after cancel=%v", none.Body)
	}
}

func TestArtifactVersionConflictAndMeta(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	first := api.artifact("repo://shop/conflict.go", "v1", map[string]any{"size_tokens": 100, "content": "alpha"})
	id := getStr(getMap(first["artifact"])["id"])
	same := api.artifact("repo://shop/conflict.go", "v1", map[string]any{"size_tokens": 100, "content": "alpha"})
	if getStr(getMap(same["artifact"])["id"]) != id {
		t.Fatalf("same artifact id mismatch")
	}
	conflict := api.request("POST", "/v1/artifacts/versions", reqOpts{Body: map[string]any{
		"ref": "repo://shop/conflict.go", "kind": "file", "version": "v1", "size_tokens": 100,
		"content": "different", "content_type": "text/plain", "acl": []any{"team:backend"}, "trust": "source_code",
	}})
	if conflict.Status != 409 || errorCode(conflict) != "ARTIFACT_VERSION_CONFLICT" {
		t.Fatalf("conflict=%d %v", conflict.Status, conflict.Body)
	}
	v2 := api.artifact("repo://shop/conflict.go", "v2", map[string]any{"size_tokens": 120, "content": "beta"})
	art := getMap(v2["artifact"])
	if getStr(art["current_version"]) != "v2" || getNum(art["revision"]) != 2 {
		t.Fatalf("artifact after v2=%v", art)
	}
	got := api.request("GET", "/v1/artifacts/"+id, reqOpts{})
	if got.Status != 200 || getStr(got.Body["current_version"]) != "v2" {
		t.Fatalf("get artifact=%d %v", got.Status, got.Body)
	}
	meta := api.request("GET", "/v1/artifacts/"+id+"/versions/v1", reqOpts{})
	if meta.Status != 200 || getStr(meta.Body["version"]) != "v1" || getNum(meta.Body["size_tokens"]) != 100 || getStr(meta.Body["trust"]) != "source_code" {
		t.Fatalf("version meta=%d %v", meta.Status, meta.Body)
	}
	if _, leaked := meta.Body["content"]; leaked {
		t.Fatalf("version meta must not include content: %v", meta.Body)
	}
	missing := api.request("GET", "/v1/artifacts/"+id+"/versions/v9", reqOpts{})
	if missing.Status != 404 || errorCode(missing) != "NOT_FOUND" {
		t.Fatalf("missing version=%d %v", missing.Status, missing.Body)
	}
}

func TestMetricsSummaryAggregatesCompletedAndFailedTasks(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(map[string]any{
		"max_active_leases": 4, "per_session_max_leases": 1, "default_max_failures": 3,
		"fairness_group": "backend",
	})
	poolID := getStr(pool["id"])
	taskA := api.task(poolID, map[string]any{"title": "A evidence", "priority": 90})
	taskB := api.task(poolID, map[string]any{
		"title": "B external", "priority": 80,
		"verification": map[string]any{"mode": "external", "required_evidence": []any{}},
	})
	taskC := api.task(poolID, map[string]any{"title": "C fails", "priority": 70, "max_failures": 1})
	token, sid, _ := api.session([]string{poolID}, nil)

	nextA := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "metrics-next-a"})
	if getStr(getMap(nextA.Body["task"])["id"]) != getStr(taskA["id"]) {
		t.Fatalf("nextA=%v", nextA.Body["task"])
	}
	leaseA := getMap(nextA.Body["lease"])
	completeA := api.request("POST", "/v1/leases/"+getStr(leaseA["id"])+"/complete", reqOpts{
		Token: token,
		Body: map[string]any{
			"fencing_token": leaseA["fencing_token"], "summary": "A done", "verification": passedTestsCheck(),
			"usage": map[string]any{
				"uncached_input_tokens": 1000, "cache_read_input_tokens": 2000,
				"cache_write_input_tokens": 100, "output_tokens": 500,
			},
		},
	})
	if completeA.Status != 200 || getStr(completeA.Body["task_status"]) != "done" {
		t.Fatalf("completeA=%d %v", completeA.Status, completeA.Body)
	}

	nextB := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "metrics-next-b"})
	if getStr(getMap(nextB.Body["task"])["id"]) != getStr(taskB["id"]) {
		t.Fatalf("nextB=%v", nextB.Body["task"])
	}
	leaseB := getMap(nextB.Body["lease"])
	completeB := api.request("POST", "/v1/leases/"+getStr(leaseB["id"])+"/complete", reqOpts{
		Token: token,
		Body: map[string]any{
			"fencing_token": leaseB["fencing_token"], "summary": "B awaiting CI",
			"usage": map[string]any{"uncached_input_tokens": 2000, "output_tokens": 1000},
		},
	})
	if getStr(completeB.Body["task_status"]) != "verification_pending" {
		t.Fatalf("completeB=%v", completeB.Body)
	}

	nextC := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "metrics-next-c"})
	if getStr(getMap(nextC.Body["task"])["id"]) != getStr(taskC["id"]) {
		t.Fatalf("nextC=%v", nextC.Body["task"])
	}
	leaseC := getMap(nextC.Body["lease"])
	failC := api.request("POST", "/v1/leases/"+getStr(leaseC["id"])+"/fail", reqOpts{
		Token: token,
		Body:  map[string]any{"fencing_token": leaseC["fencing_token"], "failure_class": "other", "summary": "cannot", "retry_requested": false},
	})
	if getStr(failC.Body["task_status"]) != "failed" {
		t.Fatalf("failC=%v", failC.Body)
	}
	verifyB := api.request("POST", "/v1/tasks/"+getStr(taskB["id"])+"/verifications", reqOpts{
		Body: map[string]any{"status": "passed", "summary": "CI green"},
	})
	if getStr(verifyB.Body["task_status"]) != "done" {
		t.Fatalf("verifyB=%v", verifyB.Body)
	}

	from := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	to := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	q := url.Values{"from": {from}, "to": {to}}
	res := api.request("GET", "/v1/metrics/summary?"+q.Encode(), reqOpts{})
	if res.Status != 200 {
		t.Fatalf("metrics=%d %v", res.Status, res.Body)
	}
	if getNum(res.Body["verified_tasks"]) != 2 || getNum(res.Body["pass_rate"]) != 0.6667 ||
		getNum(res.Body["rework_rate"]) != 0 || getNum(res.Body["tokens_per_verified_task"]) != 3300 {
		t.Fatalf("metrics core=%v", res.Body)
	}
	if got := getNum(res.Body["total_cost_usd"]); got != 0.032475 {
		t.Fatalf("total_cost_usd=%v, want 0.032475", got)
	}
	if got := getNum(res.Body["cost_per_verified_task_usd"]); got < 0.016237 || got > 0.016239 {
		t.Fatalf("cost_per_verified_task_usd=%v", got)
	}
	tokens := getMap(res.Body["tokens"])
	if getNum(tokens["uncached_input"]) != 3000 || getNum(tokens["cache_read"]) != 2000 ||
		getNum(tokens["cache_write"]) != 100 || getNum(tokens["output"]) != 1500 {
		t.Fatalf("tokens=%v", tokens)
	}
	byAssurance := getSlice(res.Body["by_assurance"])
	if len(byAssurance) != 2 {
		t.Fatalf("by_assurance=%v", byAssurance)
	}
	assurances := map[string]bool{}
	for _, raw := range byAssurance {
		m := getMap(raw)
		assurances[getStr(m["assurance"])] = true
		if getNum(m["verified_tasks"]) != 1 {
			t.Fatalf("assurance group=%v", m)
		}
	}
	if !assurances["evidence"] || !assurances["external"] {
		t.Fatalf("assurances=%v", assurances)
	}
	groups := getSlice(res.Body["fairness_groups"])
	if len(groups) != 1 || getStr(getMap(groups[0])["fairness_group"]) != "backend" || getNum(getMap(groups[0])["verified_tasks"]) != 2 {
		t.Fatalf("fairness_groups=%v", groups)
	}
	if _, ok := res.Body["p95_wait_seconds"].(float64); !ok {
		t.Fatalf("p95_wait_seconds missing: %v", res.Body["p95_wait_seconds"])
	}
	if getNum(res.Body["stale_context_incidents"]) != 0 || getNum(res.Body["conflict_incidents"]) != 0 {
		t.Fatalf("incident counters=%v", res.Body)
	}

	// Filter by assurance and pool.
	q.Set("verification_assurance", "external")
	q.Set("pool_id", poolID)
	ext := api.request("GET", "/v1/metrics/summary?"+q.Encode(), reqOpts{})
	if ext.Status != 200 || getNum(ext.Body["verified_tasks"]) != 1 || getNum(ext.Body["total_cost_usd"]) != 0.021 {
		t.Fatalf("external metrics=%d %v", ext.Status, ext.Body)
	}
	if len(getSlice(ext.Body["by_assurance"])) != 1 || getStr(getMap(getSlice(ext.Body["by_assurance"])[0])["assurance"]) != "external" {
		t.Fatalf("external by_assurance=%v", ext.Body["by_assurance"])
	}

	bad := api.request("GET", "/v1/metrics/summary?"+url.Values{"from": {"not-a-date"}, "to": {to}}.Encode(), reqOpts{})
	if bad.Status != 422 || errorCode(bad) != "VALIDATION_ERROR" {
		t.Fatalf("bad metrics=%d %v", bad.Status, bad.Body)
	}
}

func TestAuthErrorsValidationAndIfMatch(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	noAuth := api.request("GET", "/v1/pools", reqOpts{NoAuth: true})
	if noAuth.Status != 401 || errorCode(noAuth) != "UNAUTHENTICATED" {
		t.Fatalf("noAuth=%d %v", noAuth.Status, noAuth.Body)
	}
	badToken := api.request("GET", "/v1/pools", reqOpts{Token: "bogus"})
	if badToken.Status != 401 || errorCode(badToken) != "UNAUTHENTICATED" {
		t.Fatalf("badToken=%d %v", badToken.Status, badToken.Body)
	}
	health := api.request("GET", "/health", reqOpts{NoAuth: true})
	if health.Status != 200 || getStr(health.Body["status"]) != "ok" {
		t.Fatalf("health=%d %v", health.Status, health.Body)
	}
	unknown := api.request("GET", "/v1/nope", reqOpts{})
	if unknown.Status != 404 || errorCode(unknown) != "NOT_FOUND" {
		t.Fatalf("unknown=%d %v", unknown.Status, unknown.Body)
	}

	pool := api.pool(nil)
	unknownField := api.request("POST", "/v1/tasks", reqOpts{Body: map[string]any{
		"pool_id": pool["id"], "title": "x", "bogus": true,
	}})
	if unknownField.Status != 422 || errorCode(unknownField) != "VALIDATION_ERROR" {
		t.Fatalf("unknownField=%d %v", unknownField.Status, unknownField.Body)
	}
	missingIfMatch := api.request("PATCH", "/v1/pools/"+getStr(pool["id"]), reqOpts{Body: map[string]any{"name": "New name"}})
	if missingIfMatch.Status != 428 || errorCode(missingIfMatch) != "PRECONDITION_REQUIRED" {
		t.Fatalf("missingIfMatch=%d %v", missingIfMatch.Status, missingIfMatch.Body)
	}
	wrongRevision := api.request("PATCH", "/v1/pools/"+getStr(pool["id"]), reqOpts{
		Headers: map[string]string{"If-Match": `"99"`}, Body: map[string]any{"name": "New name"},
	})
	if wrongRevision.Status != 412 || errorCode(wrongRevision) != "REVISION_MISMATCH" {
		t.Fatalf("wrongRevision=%d %v", wrongRevision.Status, wrongRevision.Body)
	}
	patched := api.request("PATCH", "/v1/pools/"+getStr(pool["id"]), reqOpts{
		Headers: map[string]string{"If-Match": `W/"` + itoa(int(getNum(pool["revision"]))) + `"`},
		Body:    map[string]any{"name": "Renamed pool", "description": "updated"},
	})
	if patched.Status != 200 || getStr(patched.Body["name"]) != "Renamed pool" || getNum(patched.Body["revision"]) != 2 {
		t.Fatalf("patched=%d %v", patched.Status, patched.Body)
	}
	token, sid, _ := api.session([]string{getStr(pool["id"])}, nil)
	badWait := api.nextTask(token, sid, map[string]any{"wait_seconds": 26}, nil)
	if badWait.Status != 422 || errorCode(badWait) != "VALIDATION_ERROR" {
		t.Fatalf("badWait=%d %v", badWait.Status, badWait.Body)
	}

	// Malformed JSON returns 400 INVALID_REQUEST.
	req, _ := http.NewRequest("POST", testServer.URL+"/v1/pools", bytes.NewReader([]byte(`{"name":`)))
	req.Header.Set("Authorization", "Bearer "+testAdmin)
	req.Header.Set("Content-Type", "application/json")
	rawRes, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("malformed request: %v", err)
	}
	rawRes.Body.Close()
	if rawRes.StatusCode != 400 {
		t.Fatalf("malformed JSON status=%d, want 400", rawRes.StatusCode)
	}

	// Session tokens cannot use admin endpoints.
	sessionListPools := api.request("GET", "/v1/pools", reqOpts{Token: token})
	if sessionListPools.Status != 403 || errorCode(sessionListPools) != "FORBIDDEN" {
		t.Fatalf("sessionListPools=%d %v", sessionListPools.Status, sessionListPools.Body)
	}
}
