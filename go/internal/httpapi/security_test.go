package httpapi_test

import (
	"regexp"
	"testing"
)

type secBase struct {
	foo  map[string]any
	pool map[string]any
	t1   map[string]any
	t2   map[string]any
	aTok string
	aSid string
	bTok string
	bSid string
}

func makeSecBase(t *testing.T) secBase {
	t.Helper()
	api := testAPI{t}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1000})
	fooID := getStr(getMap(foo["artifact"])["id"])
	pool := api.pool(map[string]any{"max_active_leases": 4, "per_session_max_leases": 1})
	need := []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}}
	t1 := api.task(getStr(pool["id"]), map[string]any{"title": "Task A", "priority": 80, "context_needs": need})
	t2 := api.task(getStr(pool["id"]), map[string]any{"title": "Task B", "priority": 60, "context_needs": need})
	aTok, aSid, _ := api.session([]string{getStr(pool["id"])}, nil)
	bTok, bSid, _ := api.session([]string{getStr(pool["id"])}, map[string]any{
		"agent": map[string]any{
			"key": "test-agent", "name": "agent-b", "capabilities": taskAgentCapabilities,
			"provider": "anthropic", "model": "claude-test",
		},
	})
	return secBase{foo: foo, pool: pool, t1: t1, t2: t2, aTok: aTok, aSid: aSid, bTok: bTok, bSid: bSid}
}

func TestIsolatesSessionTokensAndEnforcesArtifactACLs(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	b := makeSecBase(t)
	secret := api.artifact("repo://shop/secret.go", "v1", map[string]any{"acl": []any{"team:other"}})
	secretID := getStr(getMap(secret["artifact"])["id"])

	cross := api.request("GET", "/v1/sessions/"+b.bSid, reqOpts{Token: b.aTok})
	if cross.Status != 403 || errorCode(cross) != "FORBIDDEN" {
		t.Fatalf("cross session=%d %v", cross.Status, cross.Body)
	}
	adminEndpoint := api.request("GET", "/v1/pools", reqOpts{Token: b.aTok})
	if adminEndpoint.Status != 403 {
		t.Fatalf("admin endpoint=%d %v", adminEndpoint.Status, adminEndpoint.Body)
	}
	listB := api.request("GET", "/v1/sessions/"+b.aSid, reqOpts{Token: b.bTok})
	if listB.Status != 403 {
		t.Fatalf("other session read=%d %v", listB.Status, listB.Body)
	}
	next := api.nextTask(b.aTok, b.aSid, nil, map[string]string{"Idempotency-Key": "sec-next-a"})
	lease := getMap(next.Body["lease"])
	if lease["id"] == nil {
		t.Fatalf("lease missing: %v", next.Body)
	}
	foreignComplete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: b.bTok,
		Body: map[string]any{
			"fencing_token": lease["fencing_token"], "summary": "hijack", "verification": passedTestsCheck(),
		},
	})
	if foreignComplete.Status != 403 {
		t.Fatalf("foreign complete=%d %v", foreignComplete.Status, foreignComplete.Body)
	}
	secretRead := api.request("POST", "/v1/sessions/"+b.aSid+"/context", reqOpts{
		Token: b.aTok, Body: map[string]any{"artifact_id": secretID, "mode": "full"},
	})
	if secretRead.Status != 404 || errorCode(secretRead) != "NOT_FOUND" {
		t.Fatalf("secret read=%d %v", secretRead.Status, secretRead.Body)
	}
	tasks := api.request("GET", "/v1/tasks?pool_id="+getStr(b.pool["id"]), reqOpts{})
	firstTaskID := getStr(getMap(getSlice(tasks.Body["items"])[0])["id"])
	verifyWithSession := api.request("POST", "/v1/tasks/"+firstTaskID+"/verifications", reqOpts{
		Token: b.aTok, Body: map[string]any{"status": "passed"},
	})
	if verifyWithSession.Status != 403 {
		t.Fatalf("verify with session=%d %v", verifyWithSession.Status, verifyWithSession.Body)
	}
}

func TestManifestSourceRestrictionsAndRevisionChecks(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	b := makeSecBase(t)
	fooID := getStr(getMap(b.foo["artifact"])["id"])
	token, sid := b.aTok, b.aSid

	initial := api.request("GET", "/v1/sessions/"+sid+"/context-manifest", reqOpts{Token: token})
	if initial.Status != 200 || getNum(initial.Body["revision"]) != 0 {
		t.Fatalf("initial manifest=%d %v", initial.Status, initial.Body)
	}
	spoofed := api.request("PUT", "/v1/sessions/"+sid+"/context-manifest", reqOpts{
		Token: token,
		Body: map[string]any{
			"base_revision": 0, "source": "gateway", "used_tokens": 1000,
			"entries": []any{map[string]any{"artifact_id": fooID, "version": "v1", "state": "in_context", "tokens": 1000}},
		},
	})
	if spoofed.Status != 403 {
		t.Fatalf("spoofed=%d %v", spoofed.Status, spoofed.Body)
	}
	ok := api.request("PUT", "/v1/sessions/"+sid+"/context-manifest", reqOpts{
		Token: token,
		Body: map[string]any{
			"base_revision": 0, "source": "snapshot", "used_tokens": 1000,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1000, "cache": map[string]any{"state": "hot", "confidence": 0.8},
			}},
		},
	})
	if ok.Status != 200 || getNum(ok.Body["manifest_revision"]) != 1 {
		t.Fatalf("ok=%d %v", ok.Status, ok.Body)
	}
	staleBase := api.request("PUT", "/v1/sessions/"+sid+"/context-manifest", reqOpts{
		Token: token,
		Body:  map[string]any{"base_revision": 0, "source": "snapshot", "entries": []any{}},
	})
	if staleBase.Status != 409 || errorCode(staleBase) != "MANIFEST_REVISION_CONFLICT" {
		t.Fatalf("staleBase=%d %v", staleBase.Status, staleBase.Body)
	}
	adminHooks := api.request("PUT", "/v1/sessions/"+sid+"/context-manifest", reqOpts{
		Body: map[string]any{
			"base_revision": 1, "source": "hooks", "used_tokens": 500,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "seen", "tokens": 500,
				"cache": map[string]any{"state": "warm", "confidence": 0.5},
			}},
		},
	})
	if adminHooks.Status != 200 || getNum(adminHooks.Body["manifest_revision"]) != 2 {
		t.Fatalf("adminHooks=%d %v", adminHooks.Status, adminHooks.Body)
	}
	manifest := api.request("GET", "/v1/sessions/"+sid+"/context-manifest", reqOpts{Token: token})
	if getStr(manifest.Body["source"]) != "hooks" || getStr(getMap(getSlice(manifest.Body["entries"])[0])["state"]) != "seen" {
		t.Fatalf("manifest=%v", manifest.Body)
	}

	events := api.request("POST", "/v1/sessions/"+sid+"/context-events", reqOpts{
		Token: token,
		Body: map[string]any{"events": []any{
			map[string]any{"type": "artifacts_seen", "artifacts": []any{
				map[string]any{"artifact_id": fooID, "version": "v1", "tokens": 1000, "position": "prefix", "cache_state": "hot"},
			}},
			map[string]any{"type": "usage", "usage": map[string]any{"uncached_input_tokens": 100, "output_tokens": 50}},
			map[string]any{"type": "compaction", "retained_artifact_ids": []any{}},
		}},
	})
	if events.Status != 200 || getNum(events.Body["manifest_revision"]) != 3 || getNum(events.Body["estimated_cost_usd"]) <= 0 {
		t.Fatalf("events=%d %v", events.Status, events.Body)
	}
	afterEvents := api.request("GET", "/v1/sessions/"+sid+"/context-manifest", reqOpts{Token: token})
	e0 := getMap(getSlice(afterEvents.Body["entries"])[0])
	if getStr(e0["state"]) != "unknown" || getStr(getMap(e0["cache"])["state"]) != "cold" {
		t.Fatalf("after events entry=%v", e0)
	}
}

func TestCloseSessionBlocksActiveLeaseAndRevokesOnRequest(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	b := makeSecBase(t)
	next := api.nextTask(b.aTok, b.aSid, nil, map[string]string{"Idempotency-Key": "close-next-a"})
	lease := getMap(next.Body["lease"])
	if lease["id"] == nil {
		t.Fatalf("lease missing: %v", next.Body)
	}
	refused := api.request("POST", "/v1/sessions/"+b.aSid+"/close", reqOpts{
		Token: b.aTok, Body: map[string]any{"revoke_leases": false},
	})
	if refused.Status != 409 || errorCode(refused) != "SESSION_LEASE_ACTIVE" {
		t.Fatalf("refused=%d %v", refused.Status, refused.Body)
	}
	closed := api.request("POST", "/v1/sessions/"+b.aSid+"/close", reqOpts{
		Token: b.aTok, Body: map[string]any{"revoke_leases": true, "reason": "test cleanup"},
	})
	if closed.Status != 200 || getStr(closed.Body["status"]) != "closed" || len(getSlice(closed.Body["active_lease_ids"])) != 0 {
		t.Fatalf("closed=%d %v", closed.Status, closed.Body)
	}
	leaseAfter := api.request("GET", "/v1/leases/"+getStr(lease["id"]), reqOpts{Token: b.aTok})
	if getStr(leaseAfter.Body["status"]) != "revoked" {
		t.Fatalf("leaseAfter=%v", leaseAfter.Body)
	}
	taskAfter := api.request("GET", "/v1/tasks/"+getStr(b.t1["id"]), reqOpts{})
	if getStr(taskAfter.Body["status"]) != "ready" || getNum(taskAfter.Body["releases"]) != 1 {
		t.Fatalf("taskAfter=%v", taskAfter.Body)
	}
	afterClose := api.nextTask(b.aTok, b.aSid, nil, map[string]string{"Idempotency-Key": "close-next-a2"})
	if afterClose.Status != 409 || errorCode(afterClose) != "SESSION_CLOSED" {
		t.Fatalf("afterClose=%d %v", afterClose.Status, afterClose.Body)
	}
	bNext := api.nextTask(b.bTok, b.bSid, nil, map[string]string{"Idempotency-Key": "close-next-b"})
	if bNext.Status != 200 || getStr(bNext.Body["result"]) != "task" || getStr(getMap(bNext.Body["task"])["id"]) != getStr(b.t1["id"]) {
		t.Fatalf("bNext=%d %v", bNext.Status, bNext.Body)
	}
}

func TestSessionBudgetExhausted(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	b := makeSecBase(t)
	api.task(getStr(b.pool["id"]), map[string]any{
		"title": "Budget task", "priority": 10,
		"context_needs": []any{map[string]any{"artifact_id": getStr(getMap(b.foo["artifact"])["id"]), "necessity": "must", "operation": "read"}},
	})
	poorTok, poorSid, _ := api.session([]string{getStr(b.pool["id"])}, map[string]any{
		"budget": map[string]any{"limit_usd": 0, "hard_limit": true},
	})
	result := api.nextTask(poorTok, poorSid, nil, nil)
	if result.Status != 200 || getStr(result.Body["result"]) != "no_task" ||
		!containsStrSlice(asStringSlice(result.Body["reason_codes"]), "SESSION_BUDGET_EXHAUSTED") {
		t.Fatalf("budget result=%d %v", result.Status, result.Body)
	}
}

func TestDependenciesBlockUnblockAndRejectCycles(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(nil)
	depA := api.task(getStr(pool["id"]), map[string]any{"title": "Dependency A", "priority": 10})
	depB := api.task(getStr(pool["id"]), map[string]any{"title": "Dependency B", "priority": 99, "dependencies": []any{depA["id"]}})
	if getStr(depA["status"]) != "ready" || getStr(depB["status"]) != "blocked" {
		t.Fatalf("statuses A=%v B=%v", depA["status"], depB["status"])
	}
	blockedBy := asStringSlice(depB["blocked_by"])
	if len(blockedBy) != 1 || blockedBy[0] != getStr(depA["id"]) {
		t.Fatalf("blocked_by=%v", blockedBy)
	}
	token, sid, _ := api.session([]string{getStr(pool["id"])}, nil)
	first := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "dep-next-1"})
	if getStr(getMap(first.Body["task"])["id"]) != getStr(depA["id"]) {
		t.Fatalf("first task=%v", first.Body["task"])
	}
	leaseA := getMap(first.Body["lease"])
	completeA := api.request("POST", "/v1/leases/"+getStr(leaseA["id"])+"/complete", reqOpts{
		Token: token,
		Body:  map[string]any{"fencing_token": leaseA["fencing_token"], "summary": "A done", "verification": passedTestsCheck()},
	})
	if completeA.Status != 200 {
		t.Fatalf("completeA=%d %v", completeA.Status, completeA.Body)
	}
	bAfter := api.request("GET", "/v1/tasks/"+getStr(depB["id"]), reqOpts{})
	if getStr(bAfter.Body["status"]) != "ready" || len(getSlice(bAfter.Body["blocked_by"])) != 0 {
		t.Fatalf("bAfter=%v", bAfter.Body)
	}
	second := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "dep-next-2"})
	if getStr(getMap(second.Body["task"])["id"]) != getStr(depB["id"]) {
		t.Fatalf("second task=%v", second.Body["task"])
	}
	unknownDep := api.request("POST", "/v1/tasks", reqOpts{Body: map[string]any{
		"pool_id": pool["id"], "title": "Bad dependency", "dependencies": []any{"task_does_not_exist"},
	}})
	if unknownDep.Status != 422 || errorCode(unknownDep) != "VALIDATION_ERROR" {
		t.Fatalf("unknownDep=%d %v", unknownDep.Status, unknownDep.Body)
	}
	c := api.task(getStr(pool["id"]), map[string]any{"title": "Cycle C"})
	d := api.task(getStr(pool["id"]), map[string]any{"title": "Cycle D"})
	patchC := api.request("PATCH", "/v1/tasks/"+getStr(c["id"]), reqOpts{
		Headers: map[string]string{"If-Match": `"` + itoa(int(getNum(c["revision"]))) + `"`},
		Body:    map[string]any{"dependencies": []any{d["id"]}},
	})
	blocked := asStringSlice(patchC.Body["blocked_by"])
	if patchC.Status != 200 || len(blocked) != 1 || blocked[0] != getStr(d["id"]) {
		t.Fatalf("patchC=%d %v", patchC.Status, patchC.Body)
	}
	patchD := api.request("PATCH", "/v1/tasks/"+getStr(d["id"]), reqOpts{
		Headers: map[string]string{"If-Match": `"` + itoa(int(getNum(d["revision"]))) + `"`},
		Body:    map[string]any{"dependencies": []any{c["id"]}},
	})
	if patchD.Status != 422 || !regexp.MustCompile(`(?i)cycle`).MatchString(getStr(getMap(patchD.Body["error"])["message"])) {
		t.Fatalf("patchD=%d %v", patchD.Status, patchD.Body)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
