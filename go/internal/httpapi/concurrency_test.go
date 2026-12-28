package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/context-broker/context-broker/internal/domain"
	"github.com/context-broker/context-broker/internal/service"
)

func testIntPtr(v int) *int { return &v }

// normalizeMap mirrors the HTTP JSON round-trip so direct service results have
// the same shape whether they came from execution (struct values) or replay
// (JSON-decoded maps).
func normalizeMap(body map[string]any) map[string]any {
	b, err := json.Marshal(body)
	if err != nil {
		return body
	}
	out := map[string]any{}
	if err := json.Unmarshal(b, &out); err != nil {
		return body
	}
	return out
}

// TestConcurrentIdempotentNextTaskDoesNotExhaustPool is a regression test for
// holding idempotency advisory-lock connections from the main DB pool: with
// more concurrent idempotent requests than pool connections, every lock holder
// waited for a transaction connection that the lock waiters held. The dedicated
// idempotency lock pool removes that circular wait.
func TestConcurrentIdempotentNextTaskDoesNotExhaustPool(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	pool := api.pool(map[string]any{"max_active_leases": 40, "per_session_max_leases": 1})
	poolID := getStr(pool["id"])

	// 15 concurrent distinct keys > main pool MaxConns (10).
	const n = 15
	for i := 0; i < n; i++ {
		api.task(poolID, map[string]any{
			"title": fmt.Sprintf("Concurrent task %02d", i), "priority": 100 - i, "capabilities": []any{"testing"},
		})
	}
	type sess struct{ token, sid string }
	sessions := make([]sess, n)
	for i := 0; i < n; i++ {
		tok, sid, _ := api.session([]string{poolID}, nil)
		sessions[i] = sess{token: tok, sid: sid}
	}

	type outcome struct {
		status int
		body   map[string]any
		err    error
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	results := make([]outcome, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			se := sessions[i]
			key := fmt.Sprintf("pool-race-%d", i)
			auth := &service.Auth{Type: "session", WorkspaceID: testWorkspace, SessionID: se.sid, Token: se.token}
			status, body, err := testSvc.NextTask(ctx, auth, se.sid, domain.NextTaskInput{
				WaitSeconds: testIntPtr(0), RequestID: key,
			}, key)
			results[i] = outcome{status: status, body: normalizeMap(body), err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	leased := map[string]bool{}
	for i, r := range results {
		if r.err != nil || r.status != 200 || getStr(r.body["result"]) != "task" {
			t.Fatalf("concurrent next_task %d failed: status=%d err=%v body=%v", i, r.status, r.err, r.body)
		}
		taskID := getStr(getMap(r.body["task"])["id"])
		if taskID == "" || leased[taskID] {
			t.Fatalf("task %q leased more than once (request %d)", taskID, i)
		}
		leased[taskID] = true
	}
	if len(leased) != n {
		t.Fatalf("leased %d unique tasks, want %d", len(leased), n)
	}

	// 12 concurrent requests with the SAME key (> pool size) must serialize and
	// all replay the exact same lease.
	const racers = 12
	extra := api.task(poolID, map[string]any{"title": "Same key race task", "priority": 99, "capabilities": []any{"testing"}})
	tok, sid, _ := api.session([]string{poolID}, nil)
	auth := &service.Auth{Type: "session", WorkspaceID: testWorkspace, SessionID: sid, Token: tok}
	key := "same-key-pool-race"
	sameResults := make([]outcome, racers)
	var wg2 sync.WaitGroup
	start2 := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg2.Add(1)
		go func(i int) {
			defer wg2.Done()
			<-start2
			status, body, err := testSvc.NextTask(ctx, auth, sid, domain.NextTaskInput{
				WaitSeconds: testIntPtr(0), RequestID: key,
			}, key)
			sameResults[i] = outcome{status: status, body: normalizeMap(body), err: err}
		}(i)
	}
	close(start2)
	wg2.Wait()
	firstLease := ""
	for i, r := range sameResults {
		if r.err != nil || r.status != 200 || getStr(r.body["result"]) != "task" {
			t.Fatalf("same-key next_task %d failed: status=%d err=%v body=%v", i, r.status, r.err, r.body)
		}
		if got := getStr(getMap(r.body["task"])["id"]); got != getStr(extra["id"]) {
			t.Fatalf("same-key racer %d leased task %s, want %s", i, got, extra["id"])
		}
		leaseID := getStr(getMap(r.body["lease"])["id"])
		if firstLease == "" {
			firstLease = leaseID
		}
		if leaseID != firstLease {
			t.Fatalf("same-key racer %d got lease %s, want replay of %s", i, leaseID, firstLease)
		}
	}
}
