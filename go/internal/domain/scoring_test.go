package domain

import (
	"math"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

func testTask(overrides func(*TaskRow)) TaskRow {
	t := TaskRow{
		ID: "task_1", WorkspaceID: "ws_test", PoolID: "pool_1", Title: "task", Goal: "goal",
		Status: "ready", Priority: 50, Value: 1,
		Verification: VerificationPolicy{Mode: "evidence", RequiredEvidence: []string{"tests"}},
		MaxFailures:  3, CreatedAt: testNow.Add(-time.Minute), UpdatedAt: testNow.Add(-time.Minute), Revision: 1,
	}
	if overrides != nil {
		overrides(&t)
	}
	return t
}

func testPool() PoolRow {
	return PoolRow{
		ID: "pool_1", WorkspaceID: "ws_test", Name: "Pool", Enabled: true, MaxActiveLeases: 10,
		PerSessionMaxLeases: 1, LeaseTTLSeconds: 900, LeaseMaxSeconds: 3600, DefaultMaxFailures: 3,
		MaxReleasesPerTask: 3, QuotaWeight: 1, Revision: 1, CreatedAt: testNow, UpdatedAt: testNow,
		SLA: SLA{TargetWaitSeconds: 600, AgingBoostPerMinute: 0.05},
	}
}

var testScoringConfig = ScoreConfig{
	ExpectedTurns: 6, ExpectedOutputTokens: 2500,
	Pricing: ScorePricing{InputPerMillionUSD: 3, OutputPerMillionUSD: 15, CacheReadPerMillionUSD: 0.3, CacheWritePerMillionUSD: 3.75},
}

func TestLockKeysOverlap(t *testing.T) {
	if !LockKeysOverlap("repo://shop/foo.go", "repo://shop/foo.go") {
		t.Fatal("exact keys should overlap")
	}
	if !LockKeysOverlap("repo://shop/pkg/", "repo://shop/pkg/a.go") {
		t.Fatal("prefix should overlap child")
	}
	if !LockKeysOverlap("repo://shop/pkg/a.go", "repo://shop/pkg/") {
		t.Fatal("child should overlap prefix")
	}
	if LockKeysOverlap("repo://shop/pkg/", "repo://shop/pkg2/a.go") {
		t.Fatal("different prefix should not overlap")
	}
	if LockKeysOverlap("repo://shop/a.go", "repo://shop/b.go") {
		t.Fatal("different files should not overlap")
	}
}

func TestWriteScopeConflicts(t *testing.T) {
	if !WriteScopeConflicts([]string{"repo://shop/foo.go"}, []string{"repo://shop/foo.go"}) {
		t.Fatal("write scope conflict expected")
	}
	if !WriteScopeConflicts([]string{"repo://shop/"}, []string{"repo://shop/foo.go"}) {
		t.Fatal("prefix write scope conflict expected")
	}
	if WriteScopeConflicts([]string{"repo://shop/foo.go"}, []string{"repo://shop/bar.go"}) {
		t.Fatal("unrelated write scope should not conflict")
	}
	if WriteScopeConflicts(nil, []string{"repo://shop/foo.go"}) {
		t.Fatal("empty write scope should not conflict")
	}
}

func TestBuildContextDelta(t *testing.T) {
	artifacts := []ArtifactLite{
		{ID: "art_foo", Ref: "repo://shop/foo.go", CurrentVersion: "v2", SizeTokens: 1800, Trust: "source_code"},
		{ID: "art_test", Ref: "repo://shop/foo_test.go", CurrentVersion: "t1", SizeTokens: 2000, Trust: "source_code"},
		{ID: "art_help", Ref: "repo://shop/helpers.go", CurrentVersion: "h1", SizeTokens: 900, Trust: "source_code"},
	}
	manifest := []ManifestEntryLite{
		{ArtifactID: "art_foo", Version: "v1", State: "in_context", CacheState: "cold", CacheConfidence: 0.5, Tokens: 1700},
		{ArtifactID: "art_test", Version: "t1", State: "in_context", CacheState: "hot", CacheConfidence: 0.9, Tokens: 2000},
	}
	needs := []ContextNeed{
		{ArtifactID: "art_foo", Necessity: "must", Operation: "read"},
		{ArtifactID: "art_test", Necessity: "must", Operation: "edit"},
		{ArtifactID: "art_help", Necessity: "may", Operation: "read"},
	}
	result := BuildContextDelta(needs, artifacts, manifest, 1, 400)
	if result.MissingMust {
		t.Fatal("unexpected missing must")
	}
	if len(result.Delta.MustRefresh) != 1 || result.Delta.MustRefresh[0].ArtifactID != "art_foo" ||
		result.Delta.MustRefresh[0].FromVersion != "v1" || result.Delta.MustRefresh[0].ToVersion != "v2" ||
		result.Delta.MustRefresh[0].Tokens != 400 {
		t.Fatalf("unexpected must_refresh: %+v", result.Delta.MustRefresh)
	}
	if len(result.Delta.AlreadyAvailable) != 1 || result.Delta.AlreadyAvailable[0].ArtifactID != "art_test" || result.Delta.AlreadyAvailable[0].Cache != "hot" {
		t.Fatalf("unexpected already_available: %+v", result.Delta.AlreadyAvailable)
	}
	if len(result.Delta.DoNotReload) != 1 || result.Delta.DoNotReload[0].ArtifactID != "art_test" {
		t.Fatalf("unexpected do_not_reload: %+v", result.Delta.DoNotReload)
	}
	if len(result.Delta.MustRead) != 0 {
		t.Fatalf("unexpected must_read: %+v", result.Delta.MustRead)
	}
	if len(result.Delta.Optional) != 1 || result.Delta.Optional[0].ArtifactID != "art_help" || result.Delta.Optional[0].Tokens != 900 {
		t.Fatalf("unexpected optional: %+v", result.Delta.Optional)
	}
	if result.Delta.EstimatedNewContextTokens != 400 {
		t.Fatalf("estimated tokens=%d, want 400", result.Delta.EstimatedNewContextTokens)
	}
	if !result.HasHot || result.ProfileDrift {
		t.Fatalf("hasHot=%v profileDrift=%v", result.HasHot, result.ProfileDrift)
	}
	if len(result.Pinned) != 3 || result.Pinned[0] != (PinnedArtifact{ArtifactID: "art_foo", Version: "v2"}) {
		t.Fatalf("unexpected pinned: %+v", result.Pinned)
	}

}

func TestBuildContextDeltaMissingMustArtifact(t *testing.T) {
	artifacts := []ArtifactLite{
		{ID: "art_foo", Ref: "repo://shop/foo.go", CurrentVersion: "v2", SizeTokens: 1800, Trust: "source_code"},
	}
	manifest := []ManifestEntryLite{
		{ArtifactID: "art_foo", Version: "v1", State: "in_context", CacheState: "cold", CacheConfidence: 0.5, Tokens: 1700},
	}
	missing := BuildContextDelta([]ContextNeed{{ArtifactID: "art_missing", Necessity: "must", Operation: "read"}}, artifacts, manifest, 1, 400)
	if !missing.MissingMust || len(missing.MissingMustArtifacts) != 1 || missing.MissingMustArtifacts[0] != "art_missing" {
		t.Fatalf("expected missing must artifact, got %+v", missing)
	}
}

func TestScoringPrefersHotLowDelta(t *testing.T) {
	artifacts := []ArtifactLite{
		{ID: "art_foo", Ref: "repo://shop/foo.go", CurrentVersion: "v1", SizeTokens: 1800, Trust: "source_code"},
		{ID: "art_test", Ref: "repo://shop/foo_test.go", CurrentVersion: "t1", SizeTokens: 2000, Trust: "source_code"},
		{ID: "art_bar", Ref: "repo://shop/bar.go", CurrentVersion: "b1", SizeTokens: 20000, Trust: "source_code"},
	}
	manifest := []ManifestEntryLite{
		{ArtifactID: "art_foo", Version: "v1", State: "in_context", CacheState: "hot", CacheConfidence: 0.9, Tokens: 1800},
	}
	pool := testPool()
	hotNeeds := []ContextNeed{
		{ArtifactID: "art_foo", Necessity: "must", Operation: "read"},
		{ArtifactID: "art_test", Necessity: "must", Operation: "edit"},
	}
	hotTask := testTask(func(t *TaskRow) { t.ID = "task_hot"; t.Priority = 50; t.Value = 3; t.ContextNeeds = hotNeeds })
	hotDelta := BuildContextDelta(hotNeeds, artifacts, manifest, 1, 400)
	hot := ScoreTask(hotTask, pool, hotDelta, false, testScoringConfig, testNow)
	if hot.Fallback || hot.Components == nil {
		t.Fatal("hot task should use context-aware scoring")
	}
	coldNeeds := []ContextNeed{{ArtifactID: "art_bar", Necessity: "must", Operation: "read"}}
	coldTask := testTask(func(t *TaskRow) { t.ID = "task_cold"; t.Priority = 95; t.Value = 4; t.ContextNeeds = coldNeeds })
	coldDelta := BuildContextDelta(coldNeeds, artifacts, manifest, 1, 400)
	cold := ScoreTask(coldTask, pool, coldDelta, false, testScoringConfig, testNow)
	if !(hot.Score > cold.Score) {
		t.Fatalf("hot score %v should exceed cold score %v", hot.Score, cold.Score)
	}
	if !contains(hot.ReasonCodes, "AFFINITY_HOT") || !contains(hot.ReasonCodes, "LOW_DELTA") {
		t.Fatalf("hot reasons: %v", hot.ReasonCodes)
	}
	if contains(cold.ReasonCodes, "AFFINITY_HOT") {
		t.Fatalf("cold reasons should not contain AFFINITY_HOT: %v", cold.ReasonCodes)
	}
	if !(cold.Components.CostAddUSD > hot.Components.CostAddUSD) {
		t.Fatalf("cold cost_add %v should exceed hot %v", cold.Components.CostAddUSD, hot.Components.CostAddUSD)
	}
}

func TestScoringFallback(t *testing.T) {
	task := testTask(func(t *TaskRow) { t.Priority = 73 })
	delta := BuildContextDelta(nil, nil, nil, 0, 400)
	result := ScoreTask(task, testPool(), delta, true, testScoringConfig, testNow)
	if !result.Fallback || result.Components != nil {
		t.Fatalf("fallback result: %+v", result)
	}
	if !contains(result.ReasonCodes, "FALLBACK_PRIORITY") {
		t.Fatalf("reasons: %v", result.ReasonCodes)
	}
	// Aging boost applies at 0.05/min for the one-minute-old task.
	if math.Abs(result.Score-73.05) > 1e-6 {
		t.Fatalf("score=%v, want 73.05", result.Score)
	}
}

func contains(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}

func TestScoreTaskLearnedPSuccessBlendsAndFallbackIgnoresIt(t *testing.T) {
	task := testTask(nil)
	pool := testPool()
	delta := DeltaResult{Familiarity: 0.9, RequiredCount: 1, NewTokens: 2000}
	base := ScoreTask(task, pool, delta, false, testScoringConfig, testNow)
	if base.Components == nil || contains(base.ReasonCodes, "LEARNED_PSUCCESS") {
		t.Fatalf("base result=%+v", base)
	}
	pRule := Clamp(0.6+0.28*delta.Familiarity-0.06*float64(task.Failures), 0.1, 0.95)
	cfg := testScoringConfig
	cfg.LearnedPSuccess = &PSuccessObservation{Successes: 8, Trials: 10, PriorStrength: 4}
	learned := ScoreTask(task, pool, delta, false, cfg, testNow)
	wantP := (8.0 + 4.0*pRule) / (10.0 + 4.0)
	if learned.Components == nil || !contains(learned.ReasonCodes, "LEARNED_PSUCCESS") {
		t.Fatalf("learned result=%+v", learned)
	}
	if diff := learned.Components.PSuccess - wantP; diff > 0.0002 || diff < -0.0002 {
		t.Fatalf("learned p_success=%v want %v", learned.Components.PSuccess, wantP)
	}
	// If historical success is worse than the rule prior, the blended score
	// decreases; the learned model is not a one-way bonus.
	cfg.LearnedPSuccess = &PSuccessObservation{Successes: 1, Trials: 10, PriorStrength: 4}
	worse := ScoreTask(task, pool, delta, false, cfg, testNow)
	if worse.Components.PSuccess >= base.Components.PSuccess || worse.Score >= base.Score {
		t.Fatalf("worse history should lower p_success/score: base=%+v worse=%+v", base.Components, worse.Components)
	}
	// Fallback ranking (baseline/shadow/plain queue) ignores the learned model.
	fallback := ScoreTask(task, pool, delta, true, cfg, testNow)
	fallbackBase := ScoreTask(task, pool, delta, true, testScoringConfig, testNow)
	if !fallback.Fallback || contains(fallback.ReasonCodes, "LEARNED_PSUCCESS") || fallback.Score != fallbackBase.Score {
		t.Fatalf("fallback should ignore learned p_success: %+v want %+v", fallback, fallbackBase)
	}
}
