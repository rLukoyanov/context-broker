package domain

import (
	"math"
	"sort"
	"time"
)

type ArtifactLite struct {
	ID             string
	Ref            string
	CurrentVersion string
	SizeTokens     int
	Trust          string
}

type ManifestEntryLite struct {
	ArtifactID      string
	Version         string
	State           string
	CacheState      string
	CacheConfidence float64
	Tokens          int
}

type AlreadyAvailable struct {
	ArtifactID string `json:"artifact_id"`
	Ref        string `json:"ref"`
	Version    string `json:"version"`
	State      string `json:"state"`
	Cache      string `json:"cache"`
}

type ReadEntry struct {
	ArtifactID string `json:"artifact_id"`
	Ref        string `json:"ref"`
	Version    string `json:"version"`
	Reason     string `json:"reason"`
	Tokens     int    `json:"tokens"`
	Trust      string `json:"trust"`
}

type RefreshEntry struct {
	ArtifactID  string `json:"artifact_id"`
	Ref         string `json:"ref"`
	FromVersion string `json:"from_version"`
	ToVersion   string `json:"to_version"`
	Reason      string `json:"reason"`
	Tokens      int    `json:"tokens"`
}

type DoNotReload struct {
	ArtifactID string `json:"artifact_id"`
	Version    string `json:"version"`
}

type ContextDelta struct {
	ManifestRevision          int                `json:"manifest_revision"`
	AlreadyAvailable          []AlreadyAvailable `json:"already_available"`
	MustRead                  []ReadEntry        `json:"must_read"`
	MustRefresh               []RefreshEntry     `json:"must_refresh"`
	ShouldRead                []ReadEntry        `json:"should_read"`
	Optional                  []ReadEntry        `json:"optional"`
	DoNotReload               []DoNotReload      `json:"do_not_reload"`
	EstimatedNewContextTokens int                `json:"estimated_new_context_tokens"`
	EstimatedCostUSD          *float64           `json:"estimated_cost_usd,omitempty"`
}

type DeltaResult struct {
	Delta                ContextDelta
	MissingMust          bool
	MissingMustArtifacts []string
	Familiarity          float64
	RequiredCount        int
	RequiredWeight       float64
	NewTokens            int
	Pinned               []PinnedArtifact
	HasAvailable         bool
	HasHot               bool
	HasFresh             bool
	ProfileDrift         bool
}

var necessityRank = map[string]int{"must": 3, "should": 2, "may": 1}
var defaultWeight = map[string]float64{"must": 1.0, "should": 0.6, "may": 0.2}

// BuildContextDelta resolves task needs against the artifact registry and the
// session manifest. It is a direct port of src/domain/scoring.ts.
func BuildContextDelta(needs []ContextNeed, artifacts []ArtifactLite, manifest []ManifestEntryLite, manifestRevision, refreshTokenCap int) DeltaResult {
	delta := ContextDelta{
		ManifestRevision: manifestRevision,
		AlreadyAvailable: []AlreadyAvailable{},
		MustRead:         []ReadEntry{},
		MustRefresh:      []RefreshEntry{},
		ShouldRead:       []ReadEntry{},
		Optional:         []ReadEntry{},
		DoNotReload:      []DoNotReload{},
	}
	byID := make(map[string]ArtifactLite, len(artifacts))
	byRef := make(map[string]ArtifactLite, len(artifacts))
	for _, a := range artifacts {
		byID[a.ID] = a
		byRef[a.Ref] = a
	}
	manifestByID := make(map[string]ManifestEntryLite, len(manifest))
	for _, m := range manifest {
		manifestByID[m.ArtifactID] = m
	}

	sorted := append([]ContextNeed(nil), needs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		return necessityRank[sorted[i].Necessity] > necessityRank[sorted[j].Necessity]
	})

	seenArtifacts := map[string]bool{}
	seenPinned := map[string]bool{}
	pinned := []PinnedArtifact{}
	missingMustArtifacts := []string{}
	missingMust := false
	profileDrift := false
	requiredWeight := 0.0
	weightedFamiliarity := 0.0
	requiredCount := 0
	newTokens := 0
	hasAvailable := false
	hasHot := false
	hasFresh := false

	for _, need := range sorted {
		necessity := need.Necessity
		if necessity == "" {
			necessity = "must"
		}
		var artifact ArtifactLite
		var ok bool
		if need.ArtifactID != "" {
			artifact, ok = byID[need.ArtifactID]
		} else if need.Ref != "" {
			artifact, ok = byRef[need.Ref]
		}
		if !ok {
			if necessity == "must" {
				missingMust = true
				key := need.ArtifactID
				if key == "" {
					key = need.Ref
				}
				if key == "" {
					key = "unknown"
				}
				missingMustArtifacts = append(missingMustArtifacts, key)
			}
			continue
		}
		if seenArtifacts[artifact.ID] {
			continue
		}
		seenArtifacts[artifact.ID] = true
		currentVersion := artifact.CurrentVersion
		if !seenPinned[artifact.ID] {
			seenPinned[artifact.ID] = true
			pinned = append(pinned, PinnedArtifact{ArtifactID: artifact.ID, Version: currentVersion})
		}
		if need.Version != "" && need.Version != currentVersion {
			profileDrift = true
		}

		entry, hasEntry := manifestByID[artifact.ID]
		isAvailable := hasEntry && entry.Version == currentVersion && entry.State == "in_context"
		needsRefresh := hasEntry && entry.Version != currentVersion
		isMissing := !isAvailable && !needsRefresh

		weight := defaultWeight[necessity]
		if need.Weight > 0 {
			weight = need.Weight
		}
		confidence := 1.0
		if need.Confidence > 0 {
			confidence = need.Confidence
		}
		weight *= confidence
		isRequired := necessity == "must" || necessity == "should"
		if isRequired {
			requiredCount++
			requiredWeight += weight
		}

		reason := need.Reason
		if reason == "" {
			switch necessity {
			case "must":
				reason = "Required context"
			case "should":
				reason = "Recommended context"
			default:
				reason = "Optional context"
			}
		}
		baseEntry := ReadEntry{
			ArtifactID: artifact.ID,
			Ref:        artifact.Ref,
			Version:    currentVersion,
			Reason:     reason,
			Tokens:     artifact.SizeTokens,
			Trust:      artifact.Trust,
		}

		switch {
		case isAvailable:
			delta.AlreadyAvailable = append(delta.AlreadyAvailable, AlreadyAvailable{
				ArtifactID: artifact.ID, Ref: artifact.Ref, Version: currentVersion, State: "in_context", Cache: entry.CacheState,
			})
			delta.DoNotReload = append(delta.DoNotReload, DoNotReload{ArtifactID: artifact.ID, Version: currentVersion})
			hasAvailable = true
			if entry.CacheState == "hot" && entry.CacheConfidence >= 0.5 {
				hasHot = true
			} else {
				hasFresh = true
			}
			if isRequired {
				weightedFamiliarity += weight
			}
		case needsRefresh:
			refreshTokens := artifact.SizeTokens
			if refreshTokens > refreshTokenCap {
				refreshTokens = refreshTokenCap
			}
			if isRequired {
				delta.MustRefresh = append(delta.MustRefresh, RefreshEntry{
					ArtifactID: artifact.ID, Ref: artifact.Ref, FromVersion: entry.Version, ToVersion: currentVersion,
					Reason: func() string {
						if need.Reason == "" {
							return "Version changed after you read it"
						}
						return need.Reason
					}(),
					Tokens: refreshTokens,
				})
				newTokens += refreshTokens
				weightedFamiliarity += weight * 0.3
			} else {
				opt := baseEntry
				opt.Tokens = refreshTokens
				opt.Reason = reason + " (stale version; refresh needed)"
				delta.Optional = append(delta.Optional, opt)
			}
		case isMissing:
			switch necessity {
			case "must":
				delta.MustRead = append(delta.MustRead, baseEntry)
				newTokens += artifact.SizeTokens
			case "should":
				delta.ShouldRead = append(delta.ShouldRead, baseEntry)
				newTokens += artifact.SizeTokens
			default:
				delta.Optional = append(delta.Optional, baseEntry)
			}
		}
	}

	delta.EstimatedNewContextTokens = newTokens
	familiarity := 0.0
	if requiredWeight > 0 {
		familiarity = weightedFamiliarity / requiredWeight
	}
	return DeltaResult{
		Delta: delta, MissingMust: missingMust, MissingMustArtifacts: missingMustArtifacts,
		Familiarity: familiarity, RequiredCount: requiredCount, RequiredWeight: requiredWeight,
		NewTokens: newTokens, Pinned: pinned, HasAvailable: hasAvailable, HasHot: hasHot,
		HasFresh: hasFresh || hasAvailable, ProfileDrift: profileDrift,
	}
}

type ScorePricing struct {
	InputPerMillionUSD      float64
	OutputPerMillionUSD     float64
	CacheReadPerMillionUSD  float64
	CacheWritePerMillionUSD float64
}

type ScoreConfig struct {
	ExpectedTurns        int
	ExpectedOutputTokens int
	Pricing              ScorePricing
	// LearnedPSuccess, when set on a non-fallback candidate, blends an
	// empirical beta-binomial success rate with the rule-based prior:
	//   p = (successes + prior_strength * p_rule) / (trials + prior_strength)
	// The scheduler only sets it when enough historical outcomes exist.
	LearnedPSuccess *PSuccessObservation
}

// PSuccessObservation is the historical outcome summary for one bucket of
// similar (pool, agent model, context size) tasks.
type PSuccessObservation struct {
	Successes     int
	Trials        int
	PriorStrength float64
}

type ScoreComponents struct {
	Value          float64 `json:"value"`
	PSuccess       float64 `json:"p_success"`
	CostAddUSD     float64 `json:"cost_add_usd"`
	CostCarryUSD   float64 `json:"cost_carry_usd"`
	CostSwitchUSD  float64 `json:"cost_switch_usd"`
	CostComputeUSD float64 `json:"cost_compute_usd"`
	CostReworkUSD  float64 `json:"cost_rework_usd"`
	RiskPenaltyUSD float64 `json:"risk_penalty_usd"`
	Score          float64 `json:"score"`
}

type ScoreResult struct {
	Score       float64
	Fallback    bool
	ReasonCodes []string
	Components  *ScoreComponents
}

func Clamp(v, min, max float64) float64 {
	return math.Min(max, math.Max(min, v))
}

func RoundUSD(v float64) float64 {
	return math.Round((v+math.SmallestNonzeroFloat64)*1e6) / 1e6
}

func agingBoost(pool PoolRow, task TaskRow, now time.Time) float64 {
	perMinute := pool.SLA.AgingBoostPerMinute
	ageMinutes := math.Max(0, now.Sub(task.CreatedAt).Minutes())
	return perMinute * ageMinutes
}

func appendUnique(list []string, items ...string) []string {
	seen := make(map[string]bool, len(list))
	for _, v := range list {
		seen[v] = true
	}
	for _, item := range items {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		list = append(list, item)
	}
	return list
}

// ScoreTask is a direct port of scoreTask in src/domain/scoring.ts.
func ScoreTask(task TaskRow, pool PoolRow, delta DeltaResult, useFallback bool, cfg ScoreConfig, now time.Time) ScoreResult {
	reasons := []string{}
	boost := agingBoost(pool, task, now)
	if task.DeadlineAt != nil {
		if task.DeadlineAt.Sub(now) <= 2*time.Hour {
			reasons = append(reasons, "SLA_AT_RISK")
		}
	}
	if boost >= 0.05 {
		reasons = append(reasons, "SLA_AGING")
	}
	if task.Priority >= 75 || task.Value >= 5 {
		reasons = append(reasons, "HIGH_VALUE")
	}

	if useFallback {
		effectivePriority := Clamp(float64(task.Priority)+boost, 0, 100)
		return ScoreResult{
			Score: RoundUSD(effectivePriority), Fallback: true,
			ReasonCodes: appendUnique([]string{"FALLBACK_PRIORITY"}, reasons...),
		}
	}

	pricing := cfg.Pricing
	valueBase := math.Max(0, task.Value)
	if valueBase == 0 {
		valueBase = 1
	}
	agingRatio := Clamp(boost/100, 0, 1)
	value := valueBase * (1 + agingRatio)
	pSuccess := Clamp(0.6+0.28*delta.Familiarity-0.06*float64(task.Failures), 0.1, 0.95)
	learned := false
	if cfg.LearnedPSuccess != nil && cfg.LearnedPSuccess.Trials > 0 && cfg.LearnedPSuccess.PriorStrength >= 0 {
		obs := cfg.LearnedPSuccess
		prior := pSuccess
		pSuccess = Clamp((float64(obs.Successes)+obs.PriorStrength*prior)/(float64(obs.Trials)+obs.PriorStrength), 0.05, 0.98)
		learned = true
	}

	newTokens := float64(delta.NewTokens)
	inputCost := newTokens * pricing.InputPerMillionUSD / 1_000_000
	carryCost := newTokens * float64(cfg.ExpectedTurns) * pricing.CacheReadPerMillionUSD / 1_000_000
	switchCost := 0.0
	outputTokens := float64(cfg.ExpectedOutputTokens) + math.Round(newTokens*0.25)
	computeCost := outputTokens * pricing.OutputPerMillionUSD / 1_000_000
	reworkCost := (1 - pSuccess) * (computeCost + inputCost)
	riskPenalty := 0.002 + 0.001*float64(task.Failures)
	if delta.ProfileDrift {
		riskPenalty += 0.001
	}
	denominator := inputCost + carryCost + switchCost + computeCost + reworkCost + riskPenalty
	score := value * pSuccess / math.Max(denominator, 1e-9)

	if delta.HasHot {
		reasons = append(reasons, "AFFINITY_HOT")
	} else if delta.HasFresh || delta.HasAvailable {
		reasons = append(reasons, "AFFINITY_FRESH")
	}
	if delta.NewTokens <= 4000 {
		reasons = append(reasons, "LOW_DELTA")
	}
	if learned {
		reasons = append(reasons, "LEARNED_PSUCCESS")
	}
	if pSuccess >= 0.75 {
		reasons = append(reasons, "SKILL_MATCH")
	}
	if delta.ProfileDrift {
		reasons = append(reasons, "TASK_CONTEXT_DRIFT")
	}
	reasons = appendUnique(nil, reasons...)

	components := &ScoreComponents{
		Value: RoundUSD(value), PSuccess: math.Round(pSuccess*10_000) / 10_000,
		CostAddUSD: RoundUSD(inputCost), CostCarryUSD: RoundUSD(carryCost), CostSwitchUSD: RoundUSD(switchCost),
		CostComputeUSD: RoundUSD(computeCost), CostReworkUSD: RoundUSD(reworkCost),
		RiskPenaltyUSD: RoundUSD(riskPenalty), Score: RoundUSD(score),
	}
	return ScoreResult{Score: score, Fallback: false, ReasonCodes: reasons, Components: components}
}
