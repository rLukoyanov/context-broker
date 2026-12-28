package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

const schedulerLockKey int64 = 742001

type budgetStatus struct {
	LimitUSD  *float64 `json:"limit_usd"`
	SpentUSD  float64  `json:"spent_usd"`
	HardLimit bool     `json:"hard_limit"`
}

type evaluatedCandidate struct {
	task    *domain.TaskRow
	pool    *domain.PoolRow
	delta   domain.DeltaResult
	score   domain.ScoreResult
	avoided bool
}

type noTask struct {
	reasonCodes      []string
	waitable         bool
	budget           budgetStatus
	manifestRevision int
}

type evaluation struct {
	noTask           *noTask
	ordered          []*evaluatedCandidate
	nonAvoided       []*evaluatedCandidate
	avoided          []*evaluatedCandidate
	budget           budgetStatus
	manifestRevision int
	policyMode       string
	recommendation   *evaluatedCandidate
}

// normalizeSessionPolicy maps a stored session policy to context|baseline|shadow.
func normalizeSessionPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "baseline":
		return "baseline"
	case "shadow":
		return "shadow"
	default:
		return "context"
	}
}

// rankCandidates orders candidates with non-avoided preferred over avoided and
// sortCandidates within each group. The first returned candidate is the winner.
func rankCandidates(cands []*evaluatedCandidate) (ordered, nonAvoided, avoided []*evaluatedCandidate) {
	for _, c := range cands {
		if c.avoided {
			avoided = append(avoided, c)
		} else {
			nonAvoided = append(nonAvoided, c)
		}
	}
	sort.SliceStable(nonAvoided, func(i, j int) bool { return sortCandidates(nonAvoided[i], nonAvoided[j]) })
	sort.SliceStable(avoided, func(i, j int) bool { return sortCandidates(avoided[i], avoided[j]) })
	var chosen *evaluatedCandidate
	if len(nonAvoided) > 0 {
		chosen = nonAvoided[0]
	} else if len(avoided) > 0 {
		chosen = avoided[0]
	}
	if chosen == nil {
		return nil, nonAvoided, avoided
	}
	rest := make([]*evaluatedCandidate, 0, len(cands)-1)
	for _, c := range cands {
		if c != chosen {
			rest = append(rest, c)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool { return sortCandidates(rest[i], rest[j]) })
	ordered = append([]*evaluatedCandidate{chosen}, rest...)
	return ordered, nonAvoided, avoided
}

// recommendationPayload is the JSON logged in decisions.recommendation for
// shadow-mode decisions (what the context-aware policy would have chosen).
func recommendationPayload(c *evaluatedCandidate) any {
	if c == nil {
		return nil
	}
	reasons := c.score.ReasonCodes
	if reasons == nil {
		reasons = []string{}
	}
	var components any
	if c.score.Components != nil {
		components = c.score.Components
	}
	return map[string]any{
		"task_id":                      c.task.ID,
		"score":                        c.score.Score,
		"fallback":                     c.score.Fallback,
		"reason_codes":                 reasons,
		"components":                   components,
		"estimated_new_context_tokens": c.delta.NewTokens,
	}
}

func budgetFrom(session *domain.SessionRow, spent float64) budgetStatus {
	var limit *float64
	if session.BudgetLimitUSD != nil {
		v := *session.BudgetLimitUSD
		limit = &v
	}
	return budgetStatus{LimitUSD: limit, SpentUSD: domain.RoundUSD(spent), HardLimit: session.BudgetHardLimit}
}

func (s *Service) estimateDeltaCost(newTokens int) float64 {
	p := s.Cfg.Pricing
	return domain.RoundUSD((float64(newTokens)*p.InputPerMillionUSD + float64(newTokens)*float64(s.Cfg.ExpectedTurns)*p.CacheReadPerMillionUSD) / 1_000_000)
}

func sortCandidates(a, b *evaluatedCandidate) bool {
	if b.score.Score != a.score.Score {
		return b.score.Score < a.score.Score // higher score first
	}
	if b.task.Priority != a.task.Priority {
		return b.task.Priority > a.task.Priority
	}
	ad := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	bd := ad
	if a.task.DeadlineAt != nil {
		ad = *a.task.DeadlineAt
	}
	if b.task.DeadlineAt != nil {
		bd = *b.task.DeadlineAt
	}
	if !ad.Equal(bd) {
		return ad.Before(bd)
	}
	if !a.task.CreatedAt.Equal(b.task.CreatedAt) {
		return a.task.CreatedAt.Before(b.task.CreatedAt)
	}
	return a.task.ID < b.task.ID
}

// evaluate implements the pull scheduler for one session inside a transaction.
// It validates pool/budget/capacity constraints, loads ready candidate tasks,
// computes per-task context deltas, applies the locality gate and scores them.
// Hard errors (closed session, lease limit, forbidden pool) are returned as
// errors; soft reasons (no tasks, quota reached, missing evidence) are no_task.
func (s *Service) evaluate(ctx context.Context, q DBTX, session *domain.SessionRow, requestedPoolIDsInput []string, now time.Time, planning bool) (*evaluation, error) {
	workspaceID := session.WorkspaceID
	sessionID := session.ID
	if session.Status != "active" {
		return nil, apperr.Conflict("SESSION_CLOSED", "Session is not active", map[string]any{"session_id": sessionID, "status": session.Status})
	}
	sessionPoolIDs := session.PoolIDs
	if sessionPoolIDs == nil {
		sessionPoolIDs = []string{}
	}
	requested := requestedPoolIDsInput
	if requested == nil {
		requested = sessionPoolIDs
	}
	requestedUnique := normalizeStringSlice(requested)
	if len(requestedUnique) == 0 {
		return nil, apperr.Validation("At least one pool must be requested", nil)
	}
	sessionPoolSet := map[string]bool{}
	for _, id := range sessionPoolIDs {
		sessionPoolSet[id] = true
	}
	for _, id := range requestedUnique {
		if !sessionPoolSet[id] {
			return nil, apperr.Forbidden("Requested pool is not available to this session", map[string]any{"pool_id": id})
		}
	}

	rows, err := q.Query(ctx, "SELECT "+poolCols+" FROM pools WHERE workspace_id=$1 AND id = ANY($2::text[])", workspaceID, requestedUnique)
	if err != nil {
		return nil, err
	}
	poolByID := map[string]*domain.PoolRow{}
	for rows.Next() {
		p, err := scanPool(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		poolByID[p.ID] = p
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, id := range requestedUnique {
		if poolByID[id] == nil {
			return nil, apperr.Forbidden("Requested pool is not available", map[string]any{"pool_id": id})
		}
	}

	spent, err := getSessionSpent(ctx, q, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	budget := budgetFrom(session, spent)
	manifestRevision := session.ManifestRevision

	activeRows, err := q.Query(ctx, `SELECT l.id, t.pool_id
		FROM leases l JOIN tasks t ON t.id = l.task_id
		WHERE l.workspace_id = $1 AND l.session_id = $2 AND l.status = 'active'
		ORDER BY l.acquired_at, l.id`, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	activeLeaseIDs := []string{}
	sessionActiveByPool := map[string]int{}
	for activeRows.Next() {
		var id, poolID string
		if err := activeRows.Scan(&id, &poolID); err != nil {
			activeRows.Close()
			return nil, err
		}
		activeLeaseIDs = append(activeLeaseIDs, id)
		sessionActiveByPool[poolID]++
	}
	err = activeRows.Err()
	activeRows.Close()
	if err != nil {
		return nil, err
	}

	pools := make([]*domain.PoolRow, 0, len(requestedUnique))
	for _, id := range requestedUnique {
		pools = append(pools, poolByID[id])
	}
	var enabledEligible []*domain.PoolRow
	allDisabled := true
	for _, p := range pools {
		if p.Enabled {
			allDisabled = false
		}
		if p.Enabled && poolSessionEligible(p, session.Agent) {
			enabledEligible = append(enabledEligible, p)
		}
	}
	var limitBlocked []*domain.PoolRow
	for _, p := range enabledEligible {
		if sessionActiveByPool[p.ID] >= p.PerSessionMaxLeases {
			limitBlocked = append(limitBlocked, p)
		}
	}
	if !planning && len(enabledEligible) > 0 && len(limitBlocked) == len(enabledEligible) && len(activeLeaseIDs) > 0 {
		return nil, apperr.New("LEASE_LIMIT_REACHED", "This session already has the maximum number of active leases", 409, map[string]any{"active_lease_ids": activeLeaseIDs}, false)
	}
	if len(enabledEligible) == 0 {
		code := "NO_MATCHING_CAPABILITIES"
		if allDisabled {
			code = "POOL_DISABLED"
		}
		return &evaluation{noTask: &noTask{reasonCodes: []string{code}, waitable: false, budget: budget, manifestRevision: manifestRevision}, budget: budget, manifestRevision: manifestRevision}, nil
	}
	if budget.LimitUSD != nil && budget.HardLimit && budget.SpentUSD >= *budget.LimitUSD {
		return &evaluation{noTask: &noTask{reasonCodes: []string{"SESSION_BUDGET_EXHAUSTED"}, waitable: false, budget: budget, manifestRevision: manifestRevision}, budget: budget, manifestRevision: manifestRevision}, nil
	}

	eligiblePoolIDs := make([]string, 0, len(enabledEligible))
	for _, p := range enabledEligible {
		eligiblePoolIDs = append(eligiblePoolIDs, p.ID)
	}
	poolActive := map[string]int{}
	if !planning {
		poolActiveRows, err := q.Query(ctx, `SELECT t.pool_id, COUNT(*)::int
			FROM leases l JOIN tasks t ON t.id = l.task_id
			WHERE l.workspace_id = $1 AND l.status = 'active' AND t.pool_id = ANY($2::text[])
			GROUP BY t.pool_id`, workspaceID, eligiblePoolIDs)
		if err != nil {
			return nil, err
		}
		for poolActiveRows.Next() {
			var poolID string
			var count int
			if err := poolActiveRows.Scan(&poolID, &count); err != nil {
				poolActiveRows.Close()
				return nil, err
			}
			poolActive[poolID] = count
		}
		err = poolActiveRows.Err()
		poolActiveRows.Close()
		if err != nil {
			return nil, err
		}
	}
	var capacityPools []*domain.PoolRow
	capacityByID := map[string]*domain.PoolRow{}
	for _, p := range enabledEligible {
		if planning || (sessionActiveByPool[p.ID] < p.PerSessionMaxLeases && poolActive[p.ID] < p.MaxActiveLeases) {
			capacityPools = append(capacityPools, p)
			capacityByID[p.ID] = p
		}
	}
	if len(capacityPools) == 0 {
		return &evaluation{noTask: &noTask{reasonCodes: []string{"POOL_QUOTA_REACHED"}, waitable: true, budget: budget, manifestRevision: manifestRevision}, budget: budget, manifestRevision: manifestRevision}, nil
	}

	manifestRows, err := loadManifestEntries(ctx, q, sessionID)
	if err != nil {
		return nil, err
	}
	manifest := make([]domain.ManifestEntryLite, 0, len(manifestRows))
	manifestArtifactIDs := make([]string, 0, len(manifestRows))
	for _, row := range manifestRows {
		manifest = append(manifest, domain.ManifestEntryLite{
			ArtifactID: row.ArtifactID, Version: row.Version, State: row.State,
			CacheState: row.CacheState, CacheConfidence: row.CacheConfidence, Tokens: row.Tokens,
		})
		manifestArtifactIDs = append(manifestArtifactIDs, row.ArtifactID)
	}

	capacityPoolIDs := make([]string, 0, len(capacityPools))
	for _, p := range capacityPools {
		capacityPoolIDs = append(capacityPoolIDs, p.ID)
	}
	// Affinity candidates (whose context needs intersect the manifest) come
	// first, then priority candidates; DISTINCT ON keeps one row per task.
	candidateRows, err := q.Query(ctx, `WITH aff AS (
		SELECT t.* FROM tasks t
		 WHERE t.workspace_id = $1 AND t.status = 'ready' AND t.pool_id = ANY($2::text[])
		   AND EXISTS (
		     SELECT 1 FROM jsonb_array_elements(t.context_needs) cn
		      WHERE cn->>'artifact_id' = ANY($3::text[])
		   )
		 ORDER BY t.priority DESC, t.deadline_at ASC NULLS LAST, t.created_at ASC
		 LIMIT 100
	), pri AS (
		SELECT t.* FROM tasks t
		 WHERE t.workspace_id = $1 AND t.status = 'ready' AND t.pool_id = ANY($2::text[])
		 ORDER BY t.priority DESC, t.deadline_at ASC NULLS LAST, t.created_at ASC
		 LIMIT 100
	)
	SELECT DISTINCT ON (id) * FROM (
		SELECT * FROM aff UNION ALL SELECT * FROM pri
	) u
	ORDER BY id`, workspaceID, capacityPoolIDs, manifestArtifactIDs)
	if err != nil {
		return nil, err
	}
	var candidates []*domain.TaskRow
	for candidateRows.Next() {
		t, err := scanTask(candidateRows)
		if err != nil {
			candidateRows.Close()
			return nil, err
		}
		candidates = append(candidates, t)
	}
	err = candidateRows.Err()
	candidateRows.Close()
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return &evaluation{noTask: &noTask{reasonCodes: []string{"NO_READY_TASKS"}, waitable: true, budget: budget, manifestRevision: manifestRevision}, budget: budget, manifestRevision: manifestRevision}, nil
	}

	needArtifactIDs := map[string]bool{}
	needRefs := map[string]bool{}
	for _, task := range candidates {
		for _, need := range task.ContextNeeds {
			if need.ArtifactID != "" {
				needArtifactIDs[need.ArtifactID] = true
			}
			if need.Ref != "" {
				needRefs[need.Ref] = true
			}
		}
	}
	artIDs := make([]string, 0, len(needArtifactIDs))
	for id := range needArtifactIDs {
		artIDs = append(artIDs, id)
	}
	artRefs := make([]string, 0, len(needRefs))
	for ref := range needRefs {
		artRefs = append(artRefs, ref)
	}
	artifactRows, err := q.Query(ctx, `SELECT `+artifactCols+` FROM artifacts
		WHERE workspace_id = $1 AND (id = ANY($2::text[]) OR ref = ANY($3::text[]))`, workspaceID, artIDs, artRefs)
	if err != nil {
		return nil, err
	}
	artifacts := make([]domain.ArtifactLite, 0)
	for artifactRows.Next() {
		a, err := scanArtifact(artifactRows)
		if err != nil {
			artifactRows.Close()
			return nil, err
		}
		artifacts = append(artifacts, domain.ArtifactLite{
			ID: a.ID, Ref: a.Ref, CurrentVersion: a.CurrentVersion, SizeTokens: a.SizeTokens, Trust: a.Trust,
		})
	}
	err = artifactRows.Err()
	artifactRows.Close()
	if err != nil {
		return nil, err
	}

	lockQuery := `SELECT rl.lock_key FROM resource_locks rl
		JOIN leases l ON l.id = rl.lease_id
		WHERE l.workspace_id = $1`
	lockArgs := []any{workspaceID}
	if planning {
		// Prefetch plans for the moment after this session's current lease
		// releases, so path locks held by the session itself must not hide
		// follow-up tasks touching the same files.
		lockQuery += ` AND l.session_id <> $2`
		lockArgs = append(lockArgs, sessionID)
	}
	lockRows, err := q.Query(ctx, lockQuery, lockArgs...)
	if err != nil {
		return nil, err
	}
	activeLockKeys := []string{}
	for lockRows.Next() {
		var key string
		if err := lockRows.Scan(&key); err != nil {
			lockRows.Close()
			return nil, err
		}
		activeLockKeys = append(activeLockKeys, key)
	}
	err = lockRows.Err()
	lockRows.Close()
	if err != nil {
		return nil, err
	}

	type draft struct {
		task    *domain.TaskRow
		pool    *domain.PoolRow
		delta   domain.DeltaResult
		avoided bool
	}
	drafts := []draft{}
	flags := struct{ noCapabilities, pathLocks, missingArtifacts bool }{}
	capabilitySet := map[string]bool{}
	for _, c := range session.Agent.Capabilities {
		capabilitySet[c] = true
	}
	for _, task := range candidates {
		poolRow := capacityByID[task.PoolID]
		if poolRow == nil {
			continue
		}
		missingCap := false
		for _, c := range task.Capabilities {
			if !capabilitySet[c] {
				missingCap = true
				break
			}
		}
		if missingCap {
			flags.noCapabilities = true
			continue
		}
		if domain.WriteScopeConflicts(task.WriteScope, activeLockKeys) {
			flags.pathLocks = true
			continue
		}
		delta := domain.BuildContextDelta(task.ContextNeeds, artifacts, manifest, manifestRevision, s.Cfg.RefreshTokenCap)
		if delta.MissingMust {
			flags.missingArtifacts = true
			continue
		}
		cost := s.estimateDeltaCost(delta.NewTokens)
		delta.Delta.EstimatedCostUSD = &cost
		avoided := task.AvoidSessionID != nil && *task.AvoidSessionID == sessionID
		drafts = append(drafts, draft{task: task, pool: poolRow, delta: delta, avoided: avoided})
	}
	if len(drafts) == 0 {
		reasonCodes := []string{}
		if flags.pathLocks {
			reasonCodes = append(reasonCodes, "PATH_LOCKS_BLOCKED")
		}
		if flags.missingArtifacts {
			reasonCodes = append(reasonCodes, "MISSING_REQUIRED_ARTIFACT")
		}
		if flags.noCapabilities {
			reasonCodes = append(reasonCodes, "NO_MATCHING_CAPABILITIES")
		}
		if len(reasonCodes) == 0 {
			reasonCodes = append(reasonCodes, "NO_READY_TASKS")
		}
		return &evaluation{noTask: &noTask{reasonCodes: reasonCodes, waitable: true, budget: budget, manifestRevision: manifestRevision}, budget: budget, manifestRevision: manifestRevision}, nil
	}

	// Locality gate: context-aware scoring is only enabled when at least one
	// candidate can actually reuse context this session already has. Otherwise
	// the broker behaves like a plain priority queue, avoiding optimization
	// overhead (and confusing scores) when there is no locality to exploit.
	hasAffinity := false
	for _, d := range drafts {
		if d.delta.HasAvailable || len(d.delta.Delta.MustRefresh) > 0 {
			hasAffinity = true
			break
		}
	}
	gateActive := len(manifestRows) > 0 && !hasAffinity
	scoreCfg := domain.ScoreConfig{
		ExpectedTurns: s.Cfg.ExpectedTurns, ExpectedOutputTokens: s.Cfg.ExpectedOutputTokens,
		Pricing: domain.ScorePricing{
			InputPerMillionUSD: s.Cfg.Pricing.InputPerMillionUSD, OutputPerMillionUSD: s.Cfg.Pricing.OutputPerMillionUSD,
			CacheReadPerMillionUSD: s.Cfg.Pricing.CacheReadPerMillionUSD, CacheWritePerMillionUSD: s.Cfg.Pricing.CacheWritePerMillionUSD,
		},
	}
	learned := effectiveLearnedSettings(s.Cfg.LearnedPSuccess)
	var learnedStats map[psuccessKey]psuccessStat
	if learned.Mode == "blend" {
		var err error
		learnedStats, err = loadPSuccessStats(ctx, q, workspaceID, capacityPoolIDs)
		if err != nil {
			return nil, err
		}
	}
	modelKey := agentModelKey(session.Agent.Provider, session.Agent.Model)
	cands := make([]*evaluatedCandidate, 0, len(drafts))
	for _, d := range drafts {
		useFallback := gateActive || len(manifestRows) == 0 || d.delta.RequiredCount == 0
		taskScoreCfg := scoreCfg
		if learned.Mode == "blend" && !useFallback {
			stat, ok := learnedStats[psuccessKey{PoolID: d.pool.ID, Model: modelKey, Bucket: contextNeedBucket(len(d.task.ContextNeeds))}]
			if ok && stat.Trials >= learned.MinSamples {
				taskScoreCfg.LearnedPSuccess = &domain.PSuccessObservation{
					Successes: stat.Successes, Trials: stat.Trials, PriorStrength: learned.PriorStrength,
				}
			}
		}
		score := domain.ScoreTask(*d.task, *d.pool, d.delta, useFallback, taskScoreCfg, now)
		if gateActive {
			hasGate := false
			for _, c := range score.ReasonCodes {
				if c == "LOCALITY_GATE_FALLBACK" {
					hasGate = true
				}
			}
			if !hasGate {
				score.ReasonCodes = append(score.ReasonCodes, "LOCALITY_GATE_FALLBACK")
			}
		}
		cands = append(cands, &evaluatedCandidate{task: d.task, pool: d.pool, delta: d.delta, score: score, avoided: d.avoided})
	}
	policyMode := normalizeSessionPolicy(session.SchedulerPolicy)
	if policyMode == "context" {
		ordered, nonAvoided, avoided := rankCandidates(cands)
		return &evaluation{ordered: ordered, nonAvoided: nonAvoided, avoided: avoided, budget: budget, manifestRevision: manifestRevision, policyMode: policyMode}, nil
	}

	// Baseline / shadow: rank candidates strictly by priority fallback
	// (priority + SLA aging). In shadow mode the context-aware winner is kept
	// as a recommendation for the decision log, but the actual lease still
	// goes to the baseline winner so production behavior is unchanged.
	baselineCands := make([]*evaluatedCandidate, 0, len(cands))
	for _, c := range cands {
		baselineScore := domain.ScoreTask(*c.task, *c.pool, c.delta, true, scoreCfg, now)
		baselineCands = append(baselineCands, &evaluatedCandidate{task: c.task, pool: c.pool, delta: c.delta, score: baselineScore, avoided: c.avoided})
	}
	ordered, nonAvoided, avoided := rankCandidates(baselineCands)
	ev := &evaluation{ordered: ordered, nonAvoided: nonAvoided, avoided: avoided, budget: budget, manifestRevision: manifestRevision, policyMode: policyMode}
	if policyMode == "shadow" {
		ctxOrdered, _, _ := rankCandidates(cands)
		if len(ctxOrdered) > 0 {
			ev.recommendation = ctxOrdered[0]
		}
	}
	return ev, nil
}

func topCandidates(ordered []*evaluatedCandidate, chosen bool, limit int) []map[string]any {
	n := limit
	if len(ordered) < n {
		n = len(ordered)
	}
	out := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		c := ordered[i]
		var components any
		if c.score.Components != nil {
			components = c.score.Components
		}
		reasonCodes := c.score.ReasonCodes
		if reasonCodes == nil {
			reasonCodes = []string{}
		}
		out = append(out, map[string]any{
			"task_id":      c.task.ID,
			"rank":         i + 1,
			"chosen":       chosen && i == 0,
			"score":        c.score.Score,
			"fallback":     c.score.Fallback,
			"reason_codes": reasonCodes,
			"components":   components,
		})
	}
	return out
}

func buildTaskPacket(task *domain.TaskRow, attempt int) map[string]any {
	failuresRemaining := task.MaxFailures - task.Failures
	if failuresRemaining < 0 {
		failuresRemaining = 0
	}
	nonNil := func(v []string) []string {
		if v == nil {
			return []string{}
		}
		return v
	}
	return map[string]any{
		"id":                  task.ID,
		"pool_id":             task.PoolID,
		"title":               task.Title,
		"goal":                task.Goal,
		"constraints":         nonNil(task.Constraints),
		"acceptance_criteria": nonNil(task.AcceptanceCriteria),
		"priority":            task.Priority,
		"attempt":             attempt,
		"failures_remaining":  failuresRemaining,
		"verification":        task.Verification,
		"write_scope":         nonNil(task.WriteScope),
	}
}

func (s *Service) insertDecision(ctx context.Context, q DBTX, workspaceID, sessionID string, requestID *string, result string, selectedTaskID *string, leaseID *string, manifestRevision int, policyMode string, fallback bool, reasonCodes []string, candidates any, recommendation any, now time.Time) (string, error) {
	if reasonCodes == nil {
		reasonCodes = []string{}
	}
	if policyMode == "" {
		policyMode = "context"
	}
	var recommendationParam any
	if recommendation != nil {
		recommendationParam = string(mustJSON(recommendation))
	}
	id := newID("dec")
	_, err := q.Exec(ctx, `INSERT INTO decisions
		(id, workspace_id, session_id, request_id, result, selected_task_id, lease_id, manifest_revision, policy, fallback, reason_codes, candidates, policy_mode, recommendation, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'rules_v0',$9,$10::jsonb,$11::jsonb,$12,$13::jsonb,$14)`,
		id, workspaceID, sessionID, requestID, result, selectedTaskID, leaseID, manifestRevision, fallback,
		string(mustJSON(reasonCodes)), string(mustJSON(candidates)), policyMode, recommendationParam, now)
	return id, err
}

func (s *Service) attemptLease(ctx context.Context, workspaceID, sessionID string, poolIDs []string, requestID *string, requestStart time.Time) (map[string]any, *noTask, error) {
	var leased map[string]any
	var none *noTask
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", schedulerLockKey); err != nil {
			return err
		}
		session, err := getSession(ctx, tx, workspaceID, sessionID, true)
		if err != nil {
			return err
		}
		now := s.now()
		ev, err := s.evaluate(ctx, tx, session, poolIDs, now, false)
		if err != nil {
			return err
		}
		if ev.noTask != nil {
			none = ev.noTask
			return nil
		}
		chosen := ev.ordered[0]
		expiresAt := now.Add(time.Duration(chosen.pool.LeaseTTLSeconds) * time.Second)
		maxExpiresAt := now.Add(time.Duration(chosen.pool.LeaseMaxSeconds) * time.Second)
		updatedTask, err := scanTask(tx.QueryRow(ctx, `UPDATE tasks SET
			status='leased', attempts_started=attempts_started+1, fencing_seq=fencing_seq+1,
			avoid_session_id=NULL, updated_at=$3, revision=revision+1
			WHERE workspace_id=$1 AND id=$2 AND status='ready'
			RETURNING `+taskCols, workspaceID, chosen.task.ID, now))
		if err != nil {
			// Unreachable under the scheduler advisory lock, kept for safety.
			return apperr.Conflict("TASK_ALREADY_LEASED", "Task was leased by another session", nil)
		}
		leaseID := newID("lease")
		waitMS := int(time.Since(requestStart).Milliseconds())
		if waitMS < 0 {
			waitMS = 0
		}
		lease, err := scanLease(tx.QueryRow(ctx, `INSERT INTO leases
			(id, workspace_id, task_id, session_id, attempt, fencing_token, status, acquired_at, expires_at, max_expires_at, pinned_artifacts, wait_ms)
			VALUES ($1,$2,$3,$4,$5,$6,'active',$7,$8,$9,$10::jsonb,$11)
			RETURNING `+leaseCols,
			leaseID, workspaceID, updatedTask.ID, sessionID, updatedTask.AttemptsStarted, updatedTask.FencingSeq,
			now, expiresAt, maxExpiresAt, string(mustJSON(chosen.delta.Pinned)), waitMS))
		if err != nil {
			return err
		}
		for _, lockKey := range normalizeStringSlice(updatedTask.WriteScope) {
			if _, err := tx.Exec(ctx, "INSERT INTO resource_locks (lease_id, lock_key, task_id, session_id) VALUES ($1,$2,$3,$4)", leaseID, lockKey, updatedTask.ID, sessionID); err != nil {
				return err
			}
		}
		decisionID, err := s.insertDecision(ctx, tx, workspaceID, sessionID, requestID, "leased", &updatedTask.ID, &leaseID, session.ManifestRevision, ev.policyMode, chosen.score.Fallback, chosen.score.ReasonCodes, topCandidates(ev.ordered, true, 3), recommendationPayload(ev.recommendation), now)
		if err != nil {
			return err
		}
		reasons := chosen.score.ReasonCodes
		if reasons == nil {
			reasons = []string{}
		}
		delta := chosen.delta.Delta
		leased = map[string]any{
			"result":         "task",
			"lease":          lease.View(),
			"task":           buildTaskPacket(updatedTask, updatedTask.AttemptsStarted),
			"context_delta":  &delta,
			"budget":         budgetFrom(session, ev.budget.SpentUSD),
			"reason_codes":   reasons,
			"retry_after_ms": nil,
			"decision_id":    decisionID,
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return leased, none, nil
}

func (s *Service) logNoTaskDecision(ctx context.Context, workspaceID, sessionID string, requestID *string, reasonCodes []string, manifestRevision int) (string, error) {
	policyMode := "context"
	if session, err := getSession(ctx, s.DB, workspaceID, sessionID, false); err == nil {
		policyMode = normalizeSessionPolicy(session.SchedulerPolicy)
	}
	return s.insertDecision(ctx, s.DB, workspaceID, sessionID, requestID, "no_task", nil, nil, manifestRevision, policyMode, false, reasonCodes, []any{}, nil, s.now())
}

func assertIdempotencyKeySource(key string) error {
	if len(key) > 200 {
		return apperr.Invalid("Idempotency key is too long (max 200 characters)")
	}
	return nil
}

// NextTask returns the next leased task for a session, long-polling up to
// wait_seconds for a task to become available. It is idempotent when a
// request_id / Idempotency-Key is supplied.
func (s *Service) NextTask(ctx context.Context, auth *Auth, sessionID string, input domain.NextTaskInput, requestIDOverride string) (int, map[string]any, error) {
	if err := AssertSessionAccess(auth, sessionID); err != nil {
		return 0, nil, err
	}
	requestID := requestIDOverride
	if requestID == "" && input.RequestID != "" {
		requestID = input.RequestID
	}
	if err := assertIdempotencyKeySource(requestID); err != nil {
		return 0, nil, err
	}
	waitSeconds := 25
	if input.WaitSeconds != nil {
		waitSeconds = *input.WaitSeconds
	}
	if waitSeconds < 0 || waitSeconds > 25 {
		return 0, nil, apperr.Validation("wait_seconds must be between 0 and 25", nil)
	}
	// The hashed payload intentionally includes the normalized wait/pools.
	payload := map[string]any{"wait_seconds": waitSeconds, "pool_ids": nil}
	if len(input.PoolIDs) > 0 {
		payload["pool_ids"] = input.PoolIDs
	}
	route := fmt.Sprintf("/sessions/%s/next-task", sessionID)
	scope := auth.SessionID
	if auth.IsAdmin() {
		scope = "admin"
	}
	var reqIDPtr *string
	if requestID != "" {
		r := requestID
		reqIDPtr = &r
	}
	status, body, err := s.RunIdempotent(ctx, idemArgs{
		WorkspaceID: auth.WorkspaceID, Scope: scope, Route: route, Key: requestID,
		RequestHash: payloadHash(payload), TTLSeconds: nextTaskIdempotencyTTL,
	}, func() (int, map[string]any, error) {
		requestStart := time.Now()
		deadline := requestStart.Add(time.Duration(waitSeconds) * time.Second)
		var last *noTask
		for {
			leased, none, err := s.attemptLease(ctx, auth.WorkspaceID, sessionID, input.PoolIDs, reqIDPtr, requestStart)
			if err != nil {
				return 0, nil, err
			}
			if leased != nil {
				return 200, leased, nil
			}
			last = none
			if !none.waitable || waitSeconds == 0 {
				break
			}
			remaining := time.Until(deadline)
			if remaining <= 0 {
				break
			}
			wait := remaining
			if wait > 250*time.Millisecond {
				wait = 250 * time.Millisecond
			}
			s.Notifier.Wait(ctx, wait)
		}
		if last == nil {
			last = &noTask{reasonCodes: []string{"WAIT_TIMEOUT"}, waitable: false, budget: budgetStatus{HardLimit: true}, manifestRevision: 0}
		}
		baseReasons := last.reasonCodes
		if len(baseReasons) == 0 {
			baseReasons = []string{"NO_READY_TASKS"}
		}
		reasonCodes := baseReasons
		if waitSeconds > 0 && last.waitable {
			reasonCodes = append([]string{"WAIT_TIMEOUT"}, baseReasons...)
		}
		decisionID, err := s.logNoTaskDecision(ctx, auth.WorkspaceID, sessionID, reqIDPtr, reasonCodes, last.manifestRevision)
		if err != nil {
			return 0, nil, err
		}
		return 200, map[string]any{
			"result":         "no_task",
			"lease":          nil,
			"task":           nil,
			"context_delta":  nil,
			"budget":         last.budget,
			"reason_codes":   reasonCodes,
			"retry_after_ms": 5000,
			"decision_id":    decisionID,
		}, nil
	})
	if err != nil {
		return 0, nil, err
	}
	return status, body, nil
}

// PeekNext previews the ranked candidates without leasing anything.
func (s *Service) PeekNext(ctx context.Context, auth *Auth, sessionID string, input domain.PeekNextInput) (int, map[string]any, error) {
	if err := AssertSessionAccess(auth, sessionID); err != nil {
		return 0, nil, err
	}
	maxCandidates := 1
	if input.MaxCandidates != nil {
		maxCandidates = *input.MaxCandidates
	}
	if maxCandidates < 1 || maxCandidates > 5 {
		return 0, nil, apperr.Validation("max_candidates must be between 1 and 5", nil)
	}
	var body map[string]any
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", schedulerLockKey); err != nil {
			return err
		}
		session, err := getSession(ctx, tx, auth.WorkspaceID, sessionID, false)
		if err != nil {
			return err
		}
		now := s.now()
		ev, err := s.evaluate(ctx, tx, session, input.PoolIDs, now, false)
		if err != nil {
			return err
		}
		if ev.noTask != nil {
			decisionID, err := s.insertDecision(ctx, tx, auth.WorkspaceID, sessionID, nil, "preview", nil, nil, session.ManifestRevision, normalizeSessionPolicy(session.SchedulerPolicy), false, ev.noTask.reasonCodes, []any{}, nil, now)
			if err != nil {
				return err
			}
			body = map[string]any{
				"result": "no_task", "candidates": []any{}, "reason_codes": ev.noTask.reasonCodes, "decision_id": decisionID,
			}
			return nil
		}
		selected := ev.ordered
		if len(selected) > maxCandidates {
			selected = selected[:maxCandidates]
		}
		logReasons := ev.ordered[0].score.ReasonCodes
		decisionID, err := s.insertDecision(ctx, tx, auth.WorkspaceID, sessionID, nil, "preview", nil, nil, session.ManifestRevision, ev.policyMode, ev.ordered[0].score.Fallback, logReasons, topCandidates(ev.ordered, false, 3), recommendationPayload(ev.recommendation), now)
		if err != nil {
			return err
		}
		previews := make([]map[string]any, 0, len(selected))
		for i, c := range selected {
			reasons := c.score.ReasonCodes
			if reasons == nil {
				reasons = []string{}
			}
			previews = append(previews, map[string]any{
				"rank": i + 1,
				"task": map[string]any{
					"id": c.task.ID, "pool_id": c.task.PoolID, "title": c.task.Title, "priority": c.task.Priority,
				},
				"estimated_new_context_tokens": c.delta.NewTokens,
				"reason_codes":                 reasons,
			})
		}
		body = map[string]any{
			"result": "preview", "candidates": previews, "reason_codes": []string{}, "decision_id": decisionID,
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return 200, body, nil
}

// GetLease returns one lease; session tokens may only see their own leases.
func (s *Service) GetLeaseForAuth(ctx context.Context, auth *Auth, leaseID string) (*domain.LeaseView, error) {
	lease, err := getLease(ctx, s.DB, auth.WorkspaceID, leaseID, false)
	if err != nil {
		return nil, err
	}
	if auth.Type == "session" && lease.SessionID != auth.SessionID {
		return nil, apperr.Forbidden("You cannot access another session's lease")
	}
	v := lease.View()
	return &v, nil
}

var _ = json.Marshal
var _ = math.Max
