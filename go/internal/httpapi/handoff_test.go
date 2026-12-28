package httpapi_test

import (
	"strings"
	"testing"
)

func TestHandoffCreatesReplacementAndPreservesPackage(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, nil, nil, map[string]any{
		"frame": map[string]any{"id": "frame_1", "version": "v1", "prefix_hash": "sha256:abc"},
	})
	// Complete the first task with usage so the handoff package contains a
	// completed task and non-zero spent budget.
	next := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "handoff-next-1"})
	if next.Status != 200 || getStr(getMap(next.Body["task"])["id"]) != getStr(s.task["id"]) {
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
	if complete.Status != 200 || getStr(complete.Body["task_status"]) != "done" {
		t.Fatalf("complete=%d %v", complete.Status, complete.Body)
	}
	// A ready task in the same pool must stay ready after handoff (handoff does
	// not lease tasks for the replacement session).
	queued := api.task(getStr(s.pool["id"]), map[string]any{"title": "Queued after handoff", "priority": 10})

	handoffRes := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{
		Token: s.token,
		Body: map[string]any{
			"reason":        "context window is getting full",
			"notes":         "tests pass; next step is finishing foo",
			"evidence_refs": []any{"repo://shop/foo.go#v1", "test://go-test"},
		},
	})
	if handoffRes.Status != 201 {
		t.Fatalf("handoff=%d %v", handoffRes.Status, handoffRes.Body)
	}
	pkg := getMap(handoffRes.Body["handoff"])
	newOut := getMap(handoffRes.Body["new_session"])
	if getStr(pkg["from_session_id"]) != s.sid || getStr(pkg["reason"]) != "context window is getting full" ||
		getStr(pkg["notes"]) != "tests pass; next step is finishing foo" ||
		len(getSlice(pkg["evidence_refs"])) != 2 ||
		getStr(pkg["summary"]) == "" {
		t.Fatalf("package=%v", pkg)
	}
	if getNum(pkg["active_leases_revoked"]) != 0 {
		t.Fatalf("active_leases_revoked=%v", pkg["active_leases_revoked"])
	}
	var newID, newToken string
	replacement := getMap(newOut["session"])
	newID = getStr(replacement["id"])
	newToken = getStr(newOut["session_token"])
	if newID == "" || newID == s.sid || newToken == "" {
		t.Fatalf("new_session=%v", newOut)
	}
	if getStr(pkg["to_session_id"]) != newID {
		t.Fatalf("to_session_id=%v want %s", pkg["to_session_id"], newID)
	}
	if getStr(replacement["status"]) != "active" || getStr(replacement["assignment_source"]) != "handoff" ||
		getStr(replacement["scheduler_policy"]) != "context" || getNum(replacement["manifest_revision"]) != 0 {
		t.Fatalf("replacement=%v", replacement)
	}
	jsonEqual(t, replacement["frame"], map[string]any{"id": "frame_1", "version": "v1", "prefix_hash": "sha256:abc"})
	if getStr(getMap(replacement["agent"])["key"]) != "test-agent" {
		t.Fatalf("replacement agent=%v", replacement["agent"])
	}
	// The trailer fields are not stored with the package; verify the package
	// carries frame, agent, manifest entries, completed tasks, budget and notes.
	if getStr(getMap(pkg["frame"])["id"]) != "frame_1" || getStr(getMap(pkg["frame"])["version"]) != "v1" {
		t.Fatalf("package frame=%v", pkg["frame"])
	}
	manifest := getMap(pkg["manifest"])
	entries := getSlice(manifest["entries"])
	if len(entries) != 1 || getStr(getMap(entries[0])["ref"]) != "repo://shop/foo.go" ||
		getStr(getMap(entries[0])["version"]) != "v1" || getStr(getMap(entries[0])["state"]) != "in_context" {
		t.Fatalf("package manifest=%v", manifest)
	}
	completed := getSlice(pkg["completed_tasks"])
	if len(completed) != 1 || getStr(getMap(completed[0])["task_id"]) != getStr(s.task["id"]) {
		t.Fatalf("package completed_tasks=%v", completed)
	}
	budget := getMap(pkg["budget"])
	if getNum(budget["spent_usd"]) <= 0 || getNum(budget["limit_usd"]) != 10 || !getBool(budget["hard_limit"]) {
		t.Fatalf("package budget=%v", budget)
	}

	source := getMap(handoffRes.Body["source_session"])
	if getStr(source["status"]) != "closed" || source["closed_at"] == nil {
		t.Fatalf("source_session=%v", source)
	}
	// Default replacement starts with a fresh (empty) manifest.
	newManifest := api.request("GET", "/v1/sessions/"+newID+"/context-manifest", reqOpts{Token: newToken})
	if newManifest.Status != 200 || len(getSlice(newManifest.Body["entries"])) != 0 || getNum(newManifest.Body["revision"]) != 0 {
		t.Fatalf("new manifest=%d %v", newManifest.Status, newManifest.Body)
	}
	// The source session is closed for new work but still readable by its token.
	closedNext := api.nextTask(s.token, s.sid, nil, nil)
	if closedNext.Status != 409 || errorCode(closedNext) != "SESSION_CLOSED" {
		t.Fatalf("closed next=%d %v", closedNext.Status, closedNext.Body)
	}
	again := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{Token: s.token, Body: map[string]any{"reason": "again"}})
	if again.Status != 409 || errorCode(again) != "SESSION_CLOSED" {
		t.Fatalf("handoff closed=%d %v", again.Status, again.Body)
	}

	// Stored handoff is readable by source/replacement session tokens and admin,
	// but not by an unrelated session token.
	handoffID := getStr(pkg["id"])
	byNew := api.request("GET", "/v1/handoffs/"+handoffID, reqOpts{Token: newToken})
	if byNew.Status != 200 || getStr(byNew.Body["id"]) != handoffID || getStr(byNew.Body["from_session_id"]) != s.sid {
		t.Fatalf("handoff by new=%d %v", byNew.Status, byNew.Body)
	}
	byAdmin := api.request("GET", "/v1/handoffs/"+handoffID, reqOpts{})
	if byAdmin.Status != 200 {
		t.Fatalf("handoff by admin=%d %v", byAdmin.Status, byAdmin.Body)
	}
	otherTok, _, _ := api.session([]string{getStr(s.pool["id"])}, nil)
	byOther := api.request("GET", "/v1/handoffs/"+handoffID, reqOpts{Token: otherTok})
	if byOther.Status != 404 {
		t.Fatalf("handoff by other=%d %v", byOther.Status, byOther.Body)
	}
	notAllowed := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{Token: otherTok, Body: map[string]any{"reason": "hijack"}})
	if notAllowed.Status != 403 {
		t.Fatalf("handoff by other session=%d %v", notAllowed.Status, notAllowed.Body)
	}
	missing := api.request("GET", "/v1/handoffs/handoff_missing", reqOpts{})
	if missing.Status != 404 {
		t.Fatalf("missing handoff=%d %v", missing.Status, missing.Body)
	}

	// Replacement session can work on the queued task with its own token.
	nextNew := api.nextTask(newToken, newID, nil, map[string]string{"Idempotency-Key": "handoff-next-2"})
	if nextNew.Status != 200 || getStr(getMap(nextNew.Body["task"])["id"]) != getStr(queued["id"]) {
		t.Fatalf("replacement next=%d %v", nextNew.Status, nextNew.Body)
	}
}

func TestHandoffCarryManifestAndOptions(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, nil, nil, nil)
	// Fork without retiring the source: source stays active, manifest entries
	// keep artifact references but confidence is halved.
	forkRes := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{
		Token: s.token,
		Body: map[string]any{
			"reason": "fork", "retire_source": false, "carry_manifest": true,
			"context_window_tokens": 50000, "reserved_output_tokens": 2000,
		},
	})
	if forkRes.Status != 201 {
		t.Fatalf("fork=%d %v", forkRes.Status, forkRes.Body)
	}
	source := getMap(forkRes.Body["source_session"])
	if getStr(source["status"]) != "active" {
		t.Fatalf("source should stay active: %v", source["status"])
	}
	newOut := getMap(forkRes.Body["new_session"])
	replacement := getMap(newOut["session"])
	newID := getStr(replacement["id"])
	newToken := getStr(newOut["session_token"])
	if getNum(replacement["manifest_revision"]) != 1 {
		t.Fatalf("manifest_revision=%v want 1", replacement["manifest_revision"])
	}
	if getNum(replacement["context_window_tokens"]) != 50000 || getNum(replacement["reserved_output_tokens"]) != 2000 {
		t.Fatalf("override tokens not applied: %v", replacement)
	}
	m := api.request("GET", "/v1/sessions/"+newID+"/context-manifest", reqOpts{Token: newToken})
	if m.Status != 200 || getNum(m.Body["revision"]) != 1 || getNum(m.Body["used_tokens"]) != 1800 {
		t.Fatalf("carried manifest=%d %v", m.Status, m.Body)
	}
	entries := getSlice(m.Body["entries"])
	if len(entries) != 1 {
		t.Fatalf("carried entries=%v", entries)
	}
	entry := getMap(entries[0])
	if getStr(entry["version"]) != "v1" || getNum(entry["tokens"]) != 1800 || getNum(getMap(entry["cache"])["confidence"]) != 0.45 {
		t.Fatalf("carried entry=%v", entry)
	}
	// Source manifest is unchanged by the fork.
	srcM := api.request("GET", "/v1/sessions/"+s.sid+"/context-manifest", reqOpts{Token: s.token})
	srcEntry := getMap(getSlice(srcM.Body["entries"])[0])
	if srcM.Status != 200 || getNum(getMap(srcEntry["cache"])["confidence"]) != 0.9 {
		t.Fatalf("source manifest changed: %v", srcM.Body)
	}

	// Handoff package only (no replacement, no retire).
	pkgOnly := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{
		Token: s.token,
		Body: map[string]any{
			"reason": "snapshot", "retire_source": false, "create_session": false,
			"notes": "only package",
		},
	})
	if pkgOnly.Status != 201 || pkgOnly.Body["new_session"] != nil {
		t.Fatalf("pkgOnly=%d %v", pkgOnly.Status, pkgOnly.Body)
	}
	if getStr(getMap(pkgOnly.Body["handoff"])["to_session_id"]) != "" {
		t.Fatalf("pkgOnly handoff=%v", pkgOnly.Body["handoff"])
	}
	if getStr(getMap(pkgOnly.Body["source_session"])["status"]) != "active" {
		t.Fatalf("pkgOnly retired source")
	}

	// Validation errors.
	longReason := strings.Repeat("x", 1001)
	bad := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{Body: map[string]any{"reason": longReason}})
	if bad.Status != 422 || errorCode(bad) != "VALIDATION_ERROR" {
		t.Fatalf("bad reason=%d %v", bad.Status, bad.Body)
	}
	badWindow := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{Body: map[string]any{"context_window_tokens": 500}})
	if badWindow.Status != 422 {
		t.Fatalf("bad window=%d %v", badWindow.Status, badWindow.Body)
	}
	badReserved := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{Body: map[string]any{"reserved_output_tokens": -1}})
	if badReserved.Status != 422 {
		t.Fatalf("bad reserved=%d %v", badReserved.Status, badReserved.Body)
	}
	badReserved2 := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{Body: map[string]any{"context_window_tokens": 10000, "reserved_output_tokens": 10000}})
	if badReserved2.Status != 422 {
		t.Fatalf("reserved >= window=%d %v", badReserved2.Status, badReserved2.Body)
	}
	badEvidence := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{Body: map[string]any{"evidence_refs": []any{strings.Repeat("e", 1001)}}})
	if badEvidence.Status != 422 {
		t.Fatalf("bad evidence=%d %v", badEvidence.Status, badEvidence.Body)
	}
}

func TestHandoffActiveLeaseBlockingAndRetireWithRevoke(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	s := seedHot(t, nil, nil, nil)
	next := api.nextTask(s.token, s.sid, nil, map[string]string{"Idempotency-Key": "handoff-lease-next"})
	if next.Status != 200 {
		t.Fatalf("next=%d %v", next.Status, next.Body)
	}
	lease := getMap(next.Body["lease"])
	blocked := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{
		Token: s.token, Body: map[string]any{"reason": "retire now"},
	})
	if blocked.Status != 409 || errorCode(blocked) != "SESSION_LEASE_ACTIVE" {
		t.Fatalf("blocked=%d %v", blocked.Status, blocked.Body)
	}
	if ids := getSlice(errorDetails(blocked)["active_lease_ids"]); len(ids) != 1 || getStr(ids[0]) != getStr(lease["id"]) {
		t.Fatalf("active_lease_ids=%v", errorDetails(blocked))
	}
	// Session and task must be untouched after the refused handoff.
	sess := api.request("GET", "/v1/sessions/"+s.sid, reqOpts{})
	if getStr(sess.Body["status"]) != "active" {
		t.Fatalf("session changed after refused handoff: %v", sess.Body["status"])
	}
	taskBefore := api.request("GET", "/v1/tasks/"+getStr(s.task["id"]), reqOpts{})
	if getStr(taskBefore.Body["status"]) != "leased" {
		t.Fatalf("task changed after refused handoff: %v", taskBefore.Body["status"])
	}

	// Retire with revoke: lease becomes revoked and task returns to ready, no
	// replacement session is created.
	retire := api.request("POST", "/v1/sessions/"+s.sid+"/handoff", reqOpts{
		Token: s.token,
		Body: map[string]any{
			"reason": "lease stale", "revoke_leases": true, "create_session": false,
		},
	})
	if retire.Status != 201 {
		t.Fatalf("retire=%d %v", retire.Status, retire.Body)
	}
	pkg := getMap(retire.Body["handoff"])
	if getNum(pkg["active_leases_revoked"]) != 1 || pkg["to_session_id"] != nil {
		t.Fatalf("retire pkg=%v", pkg)
	}
	if getStr(getMap(retire.Body["source_session"])["status"]) != "closed" {
		t.Fatalf("source not closed: %v", retire.Body["source_session"])
	}
	leaseAfter := api.request("GET", "/v1/leases/"+getStr(lease["id"]), reqOpts{Token: s.token})
	if getStr(leaseAfter.Body["status"]) != "revoked" {
		t.Fatalf("lease after retire=%v", leaseAfter.Body)
	}
	taskAfter := api.request("GET", "/v1/tasks/"+getStr(s.task["id"]), reqOpts{})
	if getStr(taskAfter.Body["status"]) != "ready" {
		t.Fatalf("task after retire=%v", taskAfter.Body["status"])
	}
}
