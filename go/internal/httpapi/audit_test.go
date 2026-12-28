package httpapi_test

import (
	"net/url"
	"testing"
)

func TestAuditLogRecordsAdminMutationsAndCursor(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	poolBody := map[string]any{"name": randomName("audit-pool")}
	for k, v := range poolDefaults {
		poolBody[k] = v
	}
	created := api.request("POST", "/v1/pools", reqOpts{
		Body: poolBody, Headers: map[string]string{"X-Request-Id": "audit-req-pool"},
	})
	if created.Status != 201 {
		t.Fatalf("create pool=%d %v", created.Status, created.Body)
	}
	poolID := getStr(created.Body["id"])
	// Failed validation must not be written to the audit log.
	bad := api.request("POST", "/v1/tasks", reqOpts{Body: map[string]any{}})
	if bad.Status != 422 || errorCode(bad) != "VALIDATION_ERROR" {
		t.Fatalf("bad task=%d %v", bad.Status, bad.Body)
	}
	// Read-only GET is not audited.
	if res := api.request("GET", "/v1/pools", reqOpts{}); res.Status != 200 {
		t.Fatalf("list pools=%d %v", res.Status, res.Body)
	}
	tok, sid, _ := api.session([]string{poolID}, nil)
	task := api.task(poolID, map[string]any{"title": "Audited task", "priority": 10, "capabilities": []any{"testing"}})
	// Session-token runtime mutation is not an admin mutation; it is not audited.
	if next := api.nextTask(tok, sid, nil, map[string]string{"Idempotency-Key": "audit-next-1"}); next.Status != 200 {
		t.Fatalf("next=%d %v", next.Status, next.Body)
	}
	_ = task

	page1 := api.request("GET", "/v1/audit-log?limit=2", reqOpts{})
	if page1.Status != 200 {
		t.Fatalf("audit log=%d %v", page1.Status, page1.Body)
	}
	items1 := getSlice(page1.Body["items"])
	if len(items1) != 2 || getStr(page1.Body["next_cursor"]) == "" {
		t.Fatalf("page1=%v", page1.Body)
	}
	// Newest admin mutations: task, session, pool.
	if getStr(getMap(items1[0])["action"]) != "POST /v1/tasks" || getStr(getMap(items1[1])["action"]) != "POST /v1/sessions" {
		t.Fatalf("page1 items=%v", items1)
	}
	page2 := api.request("GET", "/v1/audit-log?limit=2&cursor="+url.QueryEscape(getStr(page1.Body["next_cursor"])), reqOpts{})
	if page2.Status != 200 || len(getSlice(page2.Body["items"])) != 1 || page2.Body["next_cursor"] != nil {
		t.Fatalf("page2=%d %v", page2.Status, page2.Body)
	}
	poolEntry := getMap(getSlice(page2.Body["items"])[0])
	if getStr(poolEntry["action"]) != "POST /v1/pools" || getStr(poolEntry["method"]) != "POST" ||
		getStr(poolEntry["path"]) != "/v1/pools" || getStr(poolEntry["actor_type"]) != "admin" ||
		poolEntry["actor_session_id"] != nil || getNum(poolEntry["status"]) != 201 ||
		getStr(poolEntry["request_id"]) != "audit-req-pool" || getStr(poolEntry["id"]) == "" {
		t.Fatalf("pool audit entry=%v", poolEntry)
	}
	// The session next-task call was not logged (only 3 admin mutations total).
	all := api.request("GET", "/v1/audit-log?limit=100", reqOpts{})
	if got := len(getSlice(all.Body["items"])); got != 3 {
		t.Fatalf("audit entries=%d want 3: %v", got, all.Body)
	}
	filtered := api.request("GET", "/v1/audit-log?action="+url.QueryEscape("POST /v1/pools")+"&actor_type=admin", reqOpts{})
	if filtered.Status != 200 || len(getSlice(filtered.Body["items"])) != 1 {
		t.Fatalf("filtered=%d %v", filtered.Status, filtered.Body)
	}
	noSession := api.request("GET", "/v1/audit-log?actor_type=session", reqOpts{})
	if noSession.Status != 200 || len(getSlice(noSession.Body["items"])) != 0 {
		t.Fatalf("session actor filter=%d %v", noSession.Status, noSession.Body)
	}
	if badCursor := api.request("GET", "/v1/audit-log?cursor=not-base64!!", reqOpts{}); badCursor.Status != 400 {
		t.Fatalf("bad cursor=%d %v", badCursor.Status, badCursor.Body)
	}
	if denied := api.request("GET", "/v1/audit-log", reqOpts{Token: tok}); denied.Status != 403 {
		t.Fatalf("session audit access=%d %v", denied.Status, denied.Body)
	}
}

func TestRetentionDryRunThenPurgeAndAudit(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, nil, nil, nil)
	next := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "retention-next"})
	if next.Status != 200 {
		t.Fatalf("next=%d %v", next.Status, next.Body)
	}
	lease := getMap(next.Body["lease"])
	complete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
		Token: s.token,
		Body: map[string]any{
			"fencing_token": lease["fencing_token"], "summary": "done", "verification": passedTestsCheck(),
			"usage": map[string]any{"uncached_input_tokens": 1000, "output_tokens": 100},
		},
	})
	if complete.Status != 200 {
		t.Fatalf("complete=%d %v", complete.Status, complete.Body)
	}
	// Age decisions/usage/audit and expire the idempotency key.
	ctx := t.Context()
	if _, err := testPoolDB.Exec(ctx, `UPDATE decisions SET created_at = now() - interval '100 days' WHERE workspace_id=$1`, testWorkspace); err != nil {
		t.Fatal(err)
	}
	if _, err := testPoolDB.Exec(ctx, `UPDATE usage_records SET created_at = now() - interval '100 days' WHERE workspace_id=$1`, testWorkspace); err != nil {
		t.Fatal(err)
	}
	if _, err := testPoolDB.Exec(ctx, `UPDATE audit_log SET created_at = now() - interval '100 days' WHERE workspace_id=$1`, testWorkspace); err != nil {
		t.Fatal(err)
	}
	if _, err := testPoolDB.Exec(ctx, `UPDATE idempotency_keys SET expires_at = now() - interval '1 day' WHERE workspace_id=$1`, testWorkspace); err != nil {
		t.Fatal(err)
	}
	// There is one admin audit row (session creation) plus session/task from seedHot.
	var auditBefore int
	if err := testPoolDB.QueryRow(ctx, `SELECT COUNT(*) FROM audit_log WHERE workspace_id=$1`, testWorkspace).Scan(&auditBefore); err != nil || auditBefore == 0 {
		t.Fatalf("audit before=%d err=%v", auditBefore, err)
	}

	body := map[string]any{
		"decisions_older_than_days": 30, "usage_older_than_days": 30,
		"audit_older_than_days": 30, "dry_run": true,
	}
	dry := api.request("POST", "/v1/maintenance/retention", reqOpts{Body: body})
	if dry.Status != 200 || !getBool(dry.Body["dry_run"]) {
		t.Fatalf("dry run=%d %v", dry.Status, dry.Body)
	}
	deletedDry := getMap(dry.Body["deleted"])
	if getNum(deletedDry["decisions"]) < 1 || getNum(deletedDry["usage_records"]) != 1 ||
		getNum(deletedDry["audit_log"]) != float64(auditBefore) || getNum(deletedDry["idempotency_keys"]) < 1 {
		t.Fatalf("dry deleted=%v (auditBefore=%d)", deletedDry, auditBefore)
	}
	// Dry run must not delete anything: a second dry run sees the same counts
	// (plus the audit row of the dry run itself, which is recent and not counted).
	dry2 := api.request("POST", "/v1/maintenance/retention", reqOpts{Body: body})
	if dry2.Status != 200 {
		t.Fatalf("dry2=%d %v", dry2.Status, dry2.Body)
	}
	if got := getNum(getMap(dry2.Body["deleted"])["usage_records"]); got != 1 {
		t.Fatalf("dry2 usage_records=%v", got)
	}
	if got := getNum(getMap(dry2.Body["deleted"])["audit_log"]); got != float64(auditBefore) {
		t.Fatalf("dry2 audit_log=%v want %d", got, auditBefore)
	}

	body["dry_run"] = false
	run := api.request("POST", "/v1/maintenance/retention", reqOpts{Body: body})
	if run.Status != 200 || getBool(run.Body["dry_run"]) {
		t.Fatalf("run=%d %v", run.Status, run.Body)
	}
	deleted := getMap(run.Body["deleted"])
	if getNum(deleted["decisions"]) < 1 || getNum(deleted["usage_records"]) != 1 ||
		getNum(deleted["audit_log"]) != float64(auditBefore) || getNum(deleted["idempotency_keys"]) < 1 {
		t.Fatalf("deleted=%v (auditBefore=%d)", deleted, auditBefore)
	}
	// Old rows are gone; the recent retention audit entries remain.
	var usageOld, decisionsOld int
	if err := testPoolDB.QueryRow(ctx, `SELECT COUNT(*) FROM usage_records WHERE workspace_id=$1 AND created_at < now() - interval '90 days'`, testWorkspace).Scan(&usageOld); err != nil || usageOld != 0 {
		t.Fatalf("old usage remaining=%d err=%v", usageOld, err)
	}
	if err := testPoolDB.QueryRow(ctx, `SELECT COUNT(*) FROM decisions WHERE workspace_id=$1 AND created_at < now() - interval '90 days'`, testWorkspace).Scan(&decisionsOld); err != nil || decisionsOld != 0 {
		t.Fatalf("old decisions remaining=%d err=%v", decisionsOld, err)
	}
	logs := api.request("GET", "/v1/audit-log?action="+url.QueryEscape("POST /v1/maintenance/retention"), reqOpts{})
	if logs.Status != 200 || len(getSlice(logs.Body["items"])) != 3 {
		t.Fatalf("retention audit logs=%d %v", logs.Status, logs.Body)
	}
	old := api.request("GET", "/v1/audit-log?action="+url.QueryEscape("POST /v1/sessions"), reqOpts{})
	if old.Status != 200 || len(getSlice(old.Body["items"])) != 0 {
		t.Fatalf("old audit entries=%d %v", old.Status, old.Body)
	}

	// Validation and authorization.
	for _, bad := range []map[string]any{
		{"decisions_older_than_days": 0}, {"usage_older_than_days": 3651}, {"audit_older_than_days": -5},
	} {
		res := api.request("POST", "/v1/maintenance/retention", reqOpts{Body: bad})
		if res.Status != 422 || errorCode(res) != "VALIDATION_ERROR" {
			t.Fatalf("bad retention %v => %d %v", bad, res.Status, res.Body)
		}
	}
	if denied := api.request("POST", "/v1/maintenance/retention", reqOpts{Token: s.token, Body: map[string]any{}}); denied.Status != 403 {
		t.Fatalf("session retention=%d %v", denied.Status, denied.Body)
	}
}
