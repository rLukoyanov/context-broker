package service

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/batchplanner"
	"github.com/context-broker/context-broker/internal/domain"
)

type batchPairMeta struct {
	score          float64
	fallback       bool
	reasonCodes    []string
	newTokens      int
	estimatedCost  *float64
	deltaAvailable int
}

type batchSession struct {
	row      *domain.SessionRow
	manifest []domain.ManifestEntryLite
	spent    float64
	policy   string
}

// BatchPlan computes a global "next wave" assignment of ready tasks to
// available sessions using greedy initialization + local search. It never
// creates leases or mutates state: it is a planning/preview API for dispatchers
// and operators (one next task per session, respecting capacity, capability,
// context needs, write-scope conflicts and hard budget limits).
func (s *Service) BatchPlan(ctx context.Context, workspaceID string, in domain.BatchPlanInput) (map[string]any, error) {
	maxSessions := 50
	if in.MaxSessions != nil {
		if *in.MaxSessions < 1 || *in.MaxSessions > 200 {
			return nil, apperr.Validation("max_sessions must be between 1 and 200", nil)
		}
		maxSessions = *in.MaxSessions
	}
	maxTasks := 200
	if in.MaxTasks != nil {
		if *in.MaxTasks < 1 || *in.MaxTasks > 1000 {
			return nil, apperr.Validation("max_tasks must be between 1 and 1000", nil)
		}
		maxTasks = *in.MaxTasks
	}
	requestedPools := normalizeStringSlice(in.PoolIDs)
	requestedSessions := normalizeStringSlice(in.SessionIDs)

	// Load candidate sessions.
	var sessionRows []*domain.SessionRow
	if len(requestedSessions) > 0 {
		rows, err := s.DB.Query(ctx, "SELECT "+sessionCols+" FROM sessions WHERE workspace_id=$1 AND id = ANY($2::text[]) ORDER BY created_at, id", workspaceID, requestedSessions)
		if err != nil {
			return nil, err
		}
		found := map[string]bool{}
		for rows.Next() {
			sess, err := scanSession(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			found[sess.ID] = true
			if sess.Status == "active" {
				sessionRows = append(sessionRows, sess)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		for _, id := range requestedSessions {
			if !found[id] {
				return nil, apperr.NotFound("Session not found", map[string]any{"session_id": id})
			}
		}
	} else {
		rows, err := s.DB.Query(ctx, "SELECT "+sessionCols+` FROM sessions
			WHERE workspace_id=$1 AND status='active' ORDER BY created_at, id LIMIT $2`, workspaceID, maxSessions)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			sess, err := scanSession(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			sessionRows = append(sessionRows, sess)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	if len(sessionRows) == 0 {
		return emptyBatchPlan(time.Now().UTC()), nil
	}

	// Load all pools for eligibility/capacity checks.
	poolRows, err := s.DB.Query(ctx, "SELECT "+poolCols+" FROM pools WHERE workspace_id=$1", workspaceID)
	if err != nil {
		return nil, err
	}
	poolsByID := map[string]*domain.PoolRow{}
	for poolRows.Next() {
		p, err := scanPool(poolRows)
		if err != nil {
			poolRows.Close()
			return nil, err
		}
		poolsByID[p.ID] = p
	}
	err = poolRows.Err()
	poolRows.Close()
	if err != nil {
		return nil, err
	}
	requestedPoolSet := map[string]bool{}
	for _, id := range requestedPools {
		requestedPoolSet[id] = true
	}

	// Active leases by session/pool and pool totals.
	activeRows, err := s.DB.Query(ctx, `SELECT l.session_id, t.pool_id, COUNT(*)
		FROM leases l JOIN tasks t ON t.id = l.task_id
		WHERE l.workspace_id=$1 AND l.status='active' GROUP BY 1,2`, workspaceID)
	if err != nil {
		return nil, err
	}
	type spKey struct{ session, pool string }
	sessionPoolActive := map[spKey]int{}
	poolActive := map[string]int{}
	for activeRows.Next() {
		var sid, pid string
		var n int
		if err := activeRows.Scan(&sid, &pid, &n); err != nil {
			activeRows.Close()
			return nil, err
		}
		sessionPoolActive[spKey{sid, pid}] = n
		poolActive[pid] += n
	}
	err = activeRows.Err()
	activeRows.Close()
	if err != nil {
		return nil, err
	}

	// Candidate sessions: active, with at least one usable pool capacity.
	type candidate struct {
		session   *domain.SessionRow
		policy    string
		poolSet   map[string]bool
		poolOrder []string
		manifest  []domain.ManifestEntryLite
	}
	var candidates []candidate
	sessionIDs := make([]string, 0, len(sessionRows))
	for _, sess := range sessionRows {
		sessionIDs = append(sessionIDs, sess.ID)
	}
	for _, sess := range sessionRows {
		if len(requestedPools) > 0 {
			hasRequested := false
			for _, pid := range sess.PoolIDs {
				if requestedPoolSet[pid] {
					hasRequested = true
					break
				}
			}
			if !hasRequested {
				continue
			}
		}
		c := candidate{session: sess, policy: normalizeSessionPolicy(sess.SchedulerPolicy), poolSet: map[string]bool{}}
		for _, pid := range sess.PoolIDs {
			if len(requestedPools) > 0 && !requestedPoolSet[pid] {
				continue
			}
			p := poolsByID[pid]
			if p == nil || !p.Enabled || !poolSessionEligible(p, sess.Agent) {
				continue
			}
			if sessionPoolActive[spKey{sess.ID, pid}] >= p.PerSessionMaxLeases {
				continue
			}
			if poolActive[pid] >= p.MaxActiveLeases {
				continue
			}
			c.poolSet[pid] = true
			c.poolOrder = append(c.poolOrder, pid)
		}
		if len(c.poolOrder) > 0 {
			candidates = append(candidates, c)
		}
		if len(candidates) >= maxSessions {
			break
		}
	}
	if len(candidates) == 0 {
		return emptyBatchPlan(time.Now().UTC()), nil
	}

	// Hard-budget exhausted sessions are skipped.
	spentBySession := map[string]float64{}
	spentRows, err := s.DB.Query(ctx, `SELECT session_id, COALESCE(SUM(cost_usd),0)::float8 FROM usage_records
		WHERE workspace_id=$1 AND session_id = ANY($2::text[]) GROUP BY session_id`, workspaceID, sessionIDs)
	if err != nil {
		return nil, err
	}
	for spentRows.Next() {
		var sid string
		var spent float64
		if err := spentRows.Scan(&sid, &spent); err != nil {
			spentRows.Close()
			return nil, err
		}
		spentBySession[sid] = spent
	}
	err = spentRows.Err()
	spentRows.Close()
	if err != nil {
		return nil, err
	}
	kept := candidates[:0]
	for _, c := range candidates {
		sess := c.session
		if sess.BudgetLimitUSD != nil && sess.BudgetHardLimit && spentBySession[sess.ID] >= *sess.BudgetLimitUSD {
			continue
		}
		kept = append(kept, c)
	}
	candidates = kept
	if len(candidates) == 0 {
		return emptyBatchPlan(time.Now().UTC()), nil
	}

	// Candidate pools for tasks (ordered for solver pool indices).
	candidatePoolSet := map[string]bool{}
	for _, c := range candidates {
		for pid := range c.poolSet {
			candidatePoolSet[pid] = true
		}
	}
	poolIDs := make([]string, 0, len(candidatePoolSet))
	for pid := range candidatePoolSet {
		poolIDs = append(poolIDs, pid)
	}
	sort.Strings(poolIDs)
	poolIndex := map[string]int{}
	poolCapacity := make([]int, len(poolIDs))
	for i, pid := range poolIDs {
		poolIndex[pid] = i
		remaining := poolsByID[pid].MaxActiveLeases - poolActive[pid]
		if remaining < 0 {
			remaining = 0
		}
		poolCapacity[i] = remaining
	}

	// Ready tasks from candidate pools.
	taskRows, err := s.DB.Query(ctx, "SELECT "+taskCols+` FROM tasks
		WHERE workspace_id=$1 AND status='ready' AND pool_id = ANY($2::text[])
		ORDER BY priority DESC, deadline_at ASC NULLS LAST, created_at ASC, id ASC LIMIT $3`, workspaceID, poolIDs, maxTasks)
	if err != nil {
		return nil, err
	}
	var tasks []*domain.TaskRow
	for taskRows.Next() {
		t, err := scanTask(taskRows)
		if err != nil {
			taskRows.Close()
			return nil, err
		}
		tasks = append(tasks, t)
	}
	err = taskRows.Err()
	taskRows.Close()
	if err != nil {
		return nil, err
	}
	if len(tasks) == 0 {
		return emptyBatchPlan(time.Now().UTC()), nil
	}

	// Artifacts and active resource locks.
	artRows, err := s.DB.Query(ctx, `SELECT id, ref, current_version, size_tokens, trust FROM artifacts WHERE workspace_id=$1`, workspaceID)
	if err != nil {
		return nil, err
	}
	artifacts := []domain.ArtifactLite{}
	for artRows.Next() {
		var a domain.ArtifactLite
		if err := artRows.Scan(&a.ID, &a.Ref, &a.CurrentVersion, &a.SizeTokens, &a.Trust); err != nil {
			artRows.Close()
			return nil, err
		}
		artifacts = append(artifacts, a)
	}
	err = artRows.Err()
	artRows.Close()
	if err != nil {
		return nil, err
	}
	lockRows, err := s.DB.Query(ctx, `SELECT rl.lock_key FROM resource_locks rl JOIN leases l ON l.id=rl.lease_id WHERE l.workspace_id=$1`, workspaceID)
	if err != nil {
		return nil, err
	}
	activeLocks := []string{}
	for lockRows.Next() {
		var key string
		if err := lockRows.Scan(&key); err != nil {
			lockRows.Close()
			return nil, err
		}
		activeLocks = append(activeLocks, key)
	}
	err = lockRows.Err()
	lockRows.Close()
	if err != nil {
		return nil, err
	}

	now := s.now()
	scoreCfg := domain.ScoreConfig{
		ExpectedTurns: s.Cfg.ExpectedTurns, ExpectedOutputTokens: s.Cfg.ExpectedOutputTokens,
		Pricing: domain.ScorePricing{
			InputPerMillionUSD: s.Cfg.Pricing.InputPerMillionUSD, OutputPerMillionUSD: s.Cfg.Pricing.OutputPerMillionUSD,
			CacheReadPerMillionUSD: s.Cfg.Pricing.CacheReadPerMillionUSD, CacheWritePerMillionUSD: s.Cfg.Pricing.CacheWritePerMillionUSD,
		},
	}

	sessions := len(candidates)
	taskCount := len(tasks)
	scores := make([][]float64, sessions)
	meta := make([][]*batchPairMeta, sessions)
	for i := range scores {
		scores[i] = make([]float64, taskCount)
		meta[i] = make([]*batchPairMeta, taskCount)
		for j := range scores[i] {
			scores[i][j] = -1
		}
		manifestRows, err := loadManifestEntries(ctx, s.DB, candidates[i].session.ID)
		if err != nil {
			return nil, err
		}
		manifest := make([]domain.ManifestEntryLite, 0, len(manifestRows))
		for _, m := range manifestRows {
			manifest = append(manifest, domain.ManifestEntryLite{
				ArtifactID: m.ArtifactID, Version: m.Version, State: m.State,
				CacheState: m.CacheState, CacheConfidence: m.CacheConfidence, Tokens: m.Tokens,
			})
		}
		candidates[i].manifest = manifest
	}

	type draft struct {
		taskIdx int
		delta   domain.DeltaResult
	}
	for si := range candidates {
		c := &candidates[si]
		sess := c.session
		// Pre-filter tasks by hard constraints and compute deltas for locality gate.
		var drafts []draft
		hasAffinity := false
		for ti, task := range tasks {
			pid := task.PoolID
			if !c.poolSet[pid] || len(requestedPools) > 0 && !requestedPoolSet[pid] {
				continue
			}
			// One slot per session; score against current capacities first.
			pool, ok := poolsByID[pid]
			if !ok {
				continue
			}
			if sessionPoolActive[spKey{sess.ID, pid}] >= pool.PerSessionMaxLeases {
				continue
			}
			if task.AvoidSessionID != nil && *task.AvoidSessionID == sess.ID {
				continue
			}
			caps := map[string]bool{}
			for _, cc := range sess.Agent.Capabilities {
				caps[cc] = true
			}
			missingCap := false
			for _, req := range task.Capabilities {
				if !caps[req] {
					missingCap = true
					break
				}
			}
			if missingCap {
				continue
			}
			if domain.WriteScopeConflicts(task.WriteScope, activeLocks) {
				continue
			}
			delta := domain.BuildContextDelta(task.ContextNeeds, artifacts, c.manifest, sess.ManifestRevision, s.Cfg.RefreshTokenCap)
			if delta.MissingMust {
				continue
			}
			cost := s.estimateDeltaCost(delta.NewTokens)
			delta.Delta.EstimatedCostUSD = &cost
			if delta.HasAvailable || len(delta.Delta.MustRefresh) > 0 {
				hasAffinity = true
			}
			drafts = append(drafts, draft{taskIdx: ti, delta: delta})
		}
		if len(drafts) == 0 {
			continue
		}
		gateActive := len(c.manifest) > 0 && !hasAffinity
		for _, d := range drafts {
			task := tasks[d.taskIdx]
			useFallback := c.policy != "context" || gateActive || len(c.manifest) == 0 || d.delta.RequiredCount == 0
			score := domain.ScoreTask(*task, *poolsByID[task.PoolID], d.delta, useFallback, scoreCfg, now)
			if gateActive && c.policy == "context" {
				hasGate := false
				for _, rc := range score.ReasonCodes {
					if rc == "LOCALITY_GATE_FALLBACK" {
						hasGate = true
					}
				}
				if !hasGate {
					score.ReasonCodes = append(score.ReasonCodes, "LOCALITY_GATE_FALLBACK")
				}
			}
			scores[si][d.taskIdx] = score.Score
			meta[si][d.taskIdx] = &batchPairMeta{
				score: score.Score, fallback: score.Fallback, reasonCodes: score.ReasonCodes,
				newTokens: d.delta.NewTokens, estimatedCost: d.delta.Delta.EstimatedCostUSD,
			}
		}
	}

	// Task pool indices and conflicts for the solver.
	taskPoolIdx := make([]int, taskCount)
	for ti, task := range tasks {
		if idx, ok := poolIndex[task.PoolID]; ok {
			taskPoolIdx[ti] = idx
		} else {
			taskPoolIdx[ti] = -1
		}
	}
	conflict := make([][]bool, taskCount)
	for i := range conflict {
		conflict[i] = make([]bool, taskCount)
	}
	for i := 0; i < taskCount; i++ {
		for j := i + 1; j < taskCount; j++ {
			if domain.WriteScopeConflicts(tasks[i].WriteScope, tasks[j].WriteScope) {
				conflict[i][j] = true
				conflict[j][i] = true
			}
		}
	}

	solved := batchplanner.Solve(batchplanner.Input{
		Sessions: sessions, Tasks: taskCount, Scores: scores,
		TaskPool: taskPoolIdx, PoolCapacity: poolCapacity, Conflict: conflict,
	})

	assignments := make([]map[string]any, 0, len(solved.Assignments))
	for _, a := range solved.Assignments {
		sess := candidates[a.Session].session
		task := tasks[a.Task]
		pm := meta[a.Session][a.Task]
		reasons := []string{}
		fallback := false
		newTokens := 0
		var estCost any
		if pm != nil {
			fallback = pm.fallback
			if pm.reasonCodes != nil {
				reasons = pm.reasonCodes
			}
			newTokens = pm.newTokens
			if pm.estimatedCost != nil {
				estCost = *pm.estimatedCost
			}
		}
		assignments = append(assignments, map[string]any{
			"session_id": sess.ID, "session_policy": candidates[a.Session].policy,
			"agent_key": sess.Agent.Key, "agent_name": sess.Agent.Name,
			"task_id": task.ID, "task_title": task.Title, "pool_id": task.PoolID,
			"score": round6Batch(pmScore(pm)), "fallback": fallback, "reason_codes": reasons,
			"estimated_new_context_tokens": newTokens, "estimated_cost_usd": estCost,
		})
	}
	sort.SliceStable(assignments, func(i, j int) bool {
		return assignments[i]["session_id"].(string) < assignments[j]["session_id"].(string)
	})
	improvement := solved.OptimizedScore - solved.GreedyScore
	improvementPct := 0.0
	if math.Abs(solved.GreedyScore) > 1e-9 {
		improvementPct = round4Batch(improvement / solved.GreedyScore * 100)
	}
	return map[string]any{
		"generated_at": now.UTC().Format(time.RFC3339Nano),
		"policy":       "batch_local_search_v0",
		"assignments":  assignments,
		"summary": map[string]any{
			"sessions_considered": len(sessionRows), "slots": sessions, "tasks_considered": taskCount,
			"assigned": len(solved.Assignments), "unassigned_tasks": taskCount - len(solved.Assignments),
			"greedy_score": round6Batch(solved.GreedyScore), "optimized_score": round6Batch(solved.OptimizedScore),
			"improvement": round6Batch(improvement), "improvement_pct": improvementPct,
			"swaps": solved.Swaps, "replacements": solved.Replacements, "passes": solved.Passes,
		},
	}, nil
}

func pmScore(pm *batchPairMeta) float64 {
	if pm == nil {
		return 0
	}
	return pm.score
}

func round6Batch(v float64) float64 { return math.Round(v*1_000_000) / 1_000_000 }
func round4Batch(v float64) float64 { return math.Round(v*10_000) / 10_000 }

func emptyBatchPlan(now time.Time) map[string]any {
	return map[string]any{
		"generated_at": now.UTC().Format(time.RFC3339Nano),
		"policy":       "batch_local_search_v0",
		"assignments":  []any{},
		"summary": map[string]any{
			"sessions_considered": 0, "slots": 0, "tasks_considered": 0, "assigned": 0, "unassigned_tasks": 0,
			"greedy_score": 0.0, "optimized_score": 0.0, "improvement": 0.0, "improvement_pct": 0.0,
			"swaps": 0, "replacements": 0, "passes": 0,
		},
	}
}

var _ = strings.TrimSpace
