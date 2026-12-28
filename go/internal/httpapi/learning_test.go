package httpapi_test

import (
	"math"
	"testing"
)

func TestLearnedPSuccessModelEndpointAndBlend(t *testing.T) {
	resetDB(t)
	api := testAPI{t}
	foo := api.artifact("repo://shop/foo.go", "v1", map[string]any{"size_tokens": 1800})
	fooID := getStr(getMap(foo["artifact"])["id"])
	pool := api.pool(map[string]any{"max_active_leases": 20, "per_session_max_leases": 1})
	poolID := getStr(pool["id"])
	needs := []any{map[string]any{"artifact_id": fooID, "necessity": "must", "operation": "read"}}
	// 10 terminal outcomes in one bucket (pool, anthropic/claude-test, small):
	// 8 done, 2 failed.
	for i := 0; i < 10; i++ {
		overrides := map[string]any{"title": randomName("learned"), "priority": 20 + i, "capabilities": []any{"testing"}, "context_needs": needs}
		if i >= 8 {
			overrides["max_failures"] = 1
		}
		api.task(poolID, overrides)
	}
	token, sid, _ := api.session([]string{poolID}, map[string]any{
		"initial_manifest": map[string]any{
			"used_tokens": 1800,
			"entries": []any{map[string]any{
				"artifact_id": fooID, "version": "v1", "state": "in_context", "position": "prefix",
				"tokens": 1800, "cache": map[string]any{"state": "hot", "confidence": 0.9},
			}},
		},
	})
	for i := 0; i < 10; i++ {
		next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "learn-next-" + itoaTest(i)})
		if next.Status != 200 || getStr(next.Body["result"]) != "task" {
			t.Fatalf("next %d=%d %v", i, next.Status, next.Body)
		}
		lease := getMap(next.Body["lease"])
		if i < 8 {
			complete := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/complete", reqOpts{
				Token: token,
				Body: map[string]any{
					"fencing_token": lease["fencing_token"], "summary": "done", "verification": passedTestsCheck(),
				},
			})
			if complete.Status != 200 || getStr(complete.Body["task_status"]) != "done" {
				t.Fatalf("complete %d=%d %v", i, complete.Status, complete.Body)
			}
		} else {
			fail := api.request("POST", "/v1/leases/"+getStr(lease["id"])+"/fail", reqOpts{
				Token: token,
				Body: map[string]any{
					"fencing_token": lease["fencing_token"], "failure_class": "other", "summary": "cannot", "retry_requested": false,
				},
			})
			if fail.Status != 200 || getStr(fail.Body["task_status"]) != "failed" {
				t.Fatalf("fail %d=%d %v", i, fail.Status, fail.Body)
			}
		}
	}

	model := api.request("GET", "/v1/metrics/p-success-model?pool_id="+poolID, reqOpts{})
	if model.Status != 200 || getStr(model.Body["mode"]) != "blend" ||
		getNum(model.Body["prior_strength"]) != 4 || getNum(model.Body["min_samples"]) != 10 {
		t.Fatalf("model=%d %v", model.Status, model.Body)
	}
	buckets := getSlice(model.Body["buckets"])
	if len(buckets) != 1 {
		t.Fatalf("buckets=%v", buckets)
	}
	b := getMap(buckets[0])
	if getStr(b["pool_id"]) != poolID || getStr(b["model"]) != "anthropic/claude-test" ||
		getStr(b["context_bucket"]) != "small" || getNum(b["successes"]) != 8 || getNum(b["trials"]) != 10 ||
		getNum(b["empirical_success_rate"]) != 0.8 || !getBool(b["eligible"]) {
		t.Fatalf("bucket=%v", b)
	}
	// Another pool filter has no buckets; session tokens are forbidden.
	other := api.request("GET", "/v1/metrics/p-success-model?pool_id=pool_missing", reqOpts{})
	if other.Status != 200 || len(getSlice(other.Body["buckets"])) != 0 {
		t.Fatalf("other pool=%d %v", other.Status, other.Body)
	}
	denied := api.request("GET", "/v1/metrics/p-success-model", reqOpts{Token: token})
	if denied.Status != 403 {
		t.Fatalf("session model access=%d %v", denied.Status, denied.Body)
	}

	// The next candidate in the same bucket gets LEARNED_PSUCCESS with the
	// beta-binomial blend of history (8/10) and the rule prior (for a hot
	// must-read artifact familiarity is 1.0 -> p_rule = 0.88 -> p = (8+4*0.88)/14).
	api.task(poolID, map[string]any{"title": "Learned candidate", "priority": 100, "value": 1, "capabilities": []any{"testing"}, "context_needs": needs})
	next := api.nextTask(token, sid, nil, map[string]string{"Idempotency-Key": "learn-final-next"})
	if next.Status != 200 || getStr(next.Body["result"]) != "task" {
		t.Fatalf("final next=%d %v", next.Status, next.Body)
	}
	if !containsStrSlice(asStringSlice(next.Body["reason_codes"]), "LEARNED_PSUCCESS") {
		t.Fatalf("reason_codes=%v (expected LEARNED_PSUCCESS)", next.Body["reason_codes"])
	}
	decisions := api.request("GET", "/v1/sessions/"+sid+"/decisions?limit=1", reqOpts{Token: token})
	if decisions.Status != 200 {
		t.Fatalf("decisions=%d %v", decisions.Status, decisions.Body)
	}
	items := getSlice(decisions.Body["items"])
	if len(items) != 1 {
		t.Fatalf("decision items=%v", items)
	}
	cands := getSlice(getMap(items[0])["candidates"])
	if len(cands) == 0 {
		t.Fatalf("decision candidates=%v", getMap(items[0]))
	}
	components := getMap(getMap(cands[0])["components"])
	wantP := (8.0 + 4.0*(0.6+0.28*1.0)) / 14.0
	if got := getNum(components["p_success"]); math.Abs(got-wantP) > 0.0002 {
		t.Fatalf("p_success=%v want %v (components=%v)", got, wantP, components)
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
