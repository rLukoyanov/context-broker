package service

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

func p95(values []float64) *float64 {
	clean := make([]float64, 0, len(values))
	for _, v := range values {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			clean = append(clean, v)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	sort.Float64s(clean)
	idx := int(math.Ceil(0.95*float64(len(clean)))) - 1
	if idx >= len(clean) {
		idx = len(clean) - 1
	}
	if idx < 0 {
		idx = 0
	}
	out := clean[idx]
	return &out
}

func round4(v float64) float64 { return math.Round(v*10_000) / 10_000 }
func round3(v float64) float64 { return math.Round(v*1_000) / 1_000 }

type usageAgg struct {
	uncached, cacheRead, cacheWrite, output int
	cost                                    float64
}

// GetMetricsSummary computes the outcome metrics for completed/failed tasks in
// [from, to). Cost, pass rate, rework, token mix, p95 wait, assurance and
// fairness breakdowns come directly from persisted tasks, leases and usage.
func (s *Service) GetMetricsSummary(ctx context.Context, workspaceID string, query map[string]string) (map[string]any, error) {
	fromRaw := query["from"]
	toRaw := query["to"]
	from, err1 := time.Parse(time.RFC3339, fromRaw)
	to, err2 := time.Parse(time.RFC3339, toRaw)
	if fromRaw == "" || toRaw == "" || err1 != nil || err2 != nil || !from.Before(to) {
		return nil, apperr.Validation("from and to must be valid timestamps with from < to", nil)
	}
	from = from.UTC()
	to = to.UTC()
	poolID := query["pool_id"]
	assurance := query["verification_assurance"]
	if assurance != "" && assurance != "evidence" && assurance != "external" && assurance != "manual" {
		return nil, apperr.Validation("verification_assurance must be evidence, external, or manual", nil)
	}

	params := []any{workspaceID, from, to}
	poolClause := ""
	if poolID != "" {
		params = append(params, poolID)
		poolClause = " AND pool_id = $4"
	}

	doneRows, err := s.DB.Query(ctx, `SELECT `+taskCols+` FROM tasks
		WHERE workspace_id=$1 AND status='done'
		  AND completed_at >= $2 AND completed_at < $3`+poolClause, params...)
	if err != nil {
		return nil, err
	}
	var doneTasks []*domain.TaskRow
	for doneRows.Next() {
		t, err := scanTask(doneRows)
		if err != nil {
			doneRows.Close()
			return nil, err
		}
		doneTasks = append(doneTasks, t)
	}
	err = doneRows.Err()
	doneRows.Close()
	if err != nil {
		return nil, err
	}
	if assurance != "" {
		filtered := doneTasks[:0]
		for _, t := range doneTasks {
			if t.Verification.Mode == assurance {
				filtered = append(filtered, t)
			}
		}
		doneTasks = filtered
	}

	var failedCount int
	if err := s.DB.QueryRow(ctx, `SELECT COUNT(*) FROM tasks
		WHERE workspace_id=$1 AND status='failed'
		  AND failed_at >= $2 AND failed_at < $3`+poolClause, params...).Scan(&failedCount); err != nil {
		return nil, err
	}
	verifiedTasks := len(doneTasks)
	taskIDs := make([]string, 0, len(doneTasks))
	for _, t := range doneTasks {
		taskIDs = append(taskIDs, t.ID)
	}

	usageByTask := map[string]usageAgg{}
	if len(taskIDs) > 0 {
		rows, err := s.DB.Query(ctx, `SELECT task_id,
			COALESCE(SUM(uncached_input_tokens),0)::bigint,
			COALESCE(SUM(cache_read_input_tokens),0)::bigint,
			COALESCE(SUM(cache_write_input_tokens),0)::bigint,
			COALESCE(SUM(output_tokens),0)::bigint,
			COALESCE(SUM(cost_usd),0)::float8
			FROM usage_records
			WHERE workspace_id=$1 AND task_id = ANY($2::text[])
			GROUP BY task_id`, workspaceID, taskIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var taskID string
			var u usageAgg
			if err := rows.Scan(&taskID, &u.uncached, &u.cacheRead, &u.cacheWrite, &u.output, &u.cost); err != nil {
				rows.Close()
				return nil, err
			}
			usageByTask[taskID] = u
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}

	waitsByTask := map[string][]float64{}
	var allWaits []float64
	if len(taskIDs) > 0 {
		rows, err := s.DB.Query(ctx, `SELECT task_id, wait_ms FROM leases
			WHERE workspace_id=$1 AND task_id = ANY($2::text[])`, workspaceID, taskIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var taskID string
			var waitMS *int
			if err := rows.Scan(&taskID, &waitMS); err != nil {
				rows.Close()
				return nil, err
			}
			if waitMS == nil {
				continue
			}
			w := float64(*waitMS)
			allWaits = append(allWaits, w)
			waitsByTask[taskID] = append(waitsByTask[taskID], w)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}

	type assuranceGroup struct {
		count int
		cost  float64
	}
	byAssurance := map[string]*assuranceGroup{}
	totalCost := 0.0
	totalTokens := 0
	uncached, cacheRead, cacheWrite, output := 0, 0, 0, 0
	for _, task := range doneTasks {
		u := usageByTask[task.ID]
		totalCost += u.cost
		uncached += u.uncached
		cacheRead += u.cacheRead
		cacheWrite += u.cacheWrite
		output += u.output
		totalTokens += u.uncached + u.cacheRead + u.cacheWrite + u.output
		g := byAssurance[task.Verification.Mode]
		if g == nil {
			g = &assuranceGroup{}
			byAssurance[task.Verification.Mode] = g
		}
		g.count++
		g.cost += u.cost
	}

	poolIDs := make([]string, 0)
	seenPools := map[string]bool{}
	for _, t := range doneTasks {
		if !seenPools[t.PoolID] {
			seenPools[t.PoolID] = true
			poolIDs = append(poolIDs, t.PoolID)
		}
	}
	fairnessByID := map[string]*string{}
	if len(poolIDs) > 0 {
		rows, err := s.DB.Query(ctx, "SELECT id, fairness_group FROM pools WHERE workspace_id=$1 AND id = ANY($2::text[])", workspaceID, poolIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var fg *string
			if err := rows.Scan(&id, &fg); err != nil {
				rows.Close()
				return nil, err
			}
			fairnessByID[id] = fg
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	type fairnessGroup struct {
		count int
		waits []float64
	}
	fairnessMap := map[string]*fairnessGroup{}
	for _, task := range doneTasks {
		fg := "unassigned"
		if p, ok := fairnessByID[task.PoolID]; ok && p != nil {
			fg = *p
		}
		g := fairnessMap[fg]
		if g == nil {
			g = &fairnessGroup{}
			fairnessMap[fg] = g
		}
		g.count++
		g.waits = append(g.waits, waitsByTask[task.ID]...)
	}

	reworked := 0
	for _, t := range doneTasks {
		if t.AttemptsStarted > 1 {
			reworked++
		}
	}
	totalTerminal := verifiedTasks + failedCount
	p95WaitMS := p95(allWaits)

	var costPerTask, passRate, reworkRate, p95WaitSeconds, tokensPerTask any
	if verifiedTasks > 0 {
		costPerTask = domain.RoundUSD(totalCost / float64(verifiedTasks))
		reworkRate = round4(float64(reworked) / float64(verifiedTasks))
		tokensPerTask = int(math.Round(float64(totalTokens) / float64(verifiedTasks)))
	}
	if totalTerminal > 0 {
		passRate = round4(float64(verifiedTasks) / float64(totalTerminal))
	}
	if p95WaitMS != nil {
		p95WaitSeconds = round3(*p95WaitMS / 1000)
	}

	byAssuranceOut := make([]map[string]any, 0, len(byAssurance))
	for level, g := range byAssurance {
		var cpt any
		if g.count > 0 {
			cpt = domain.RoundUSD(g.cost / float64(g.count))
		}
		byAssuranceOut = append(byAssuranceOut, map[string]any{
			"assurance": level, "verified_tasks": g.count, "cost_per_verified_task_usd": cpt,
		})
	}
	sort.Slice(byAssuranceOut, func(i, j int) bool {
		return byAssuranceOut[i]["assurance"].(string) < byAssuranceOut[j]["assurance"].(string)
	})
	fairnessOut := make([]map[string]any, 0, len(fairnessMap))
	for group, g := range fairnessMap {
		gp := p95(g.waits)
		var gp95 any
		if gp != nil {
			gp95 = round3(*gp / 1000)
		}
		fairnessOut = append(fairnessOut, map[string]any{
			"fairness_group": group, "verified_tasks": g.count, "p95_wait_seconds": gp95,
		})
	}
	sort.Slice(fairnessOut, func(i, j int) bool {
		return fairnessOut[i]["fairness_group"].(string) < fairnessOut[j]["fairness_group"].(string)
	})

	return map[string]any{
		"from":                       from.Format(time.RFC3339Nano),
		"to":                         to.Format(time.RFC3339Nano),
		"verified_tasks":             verifiedTasks,
		"total_cost_usd":             domain.RoundUSD(totalCost),
		"cost_per_verified_task_usd": costPerTask,
		"pass_rate":                  passRate,
		"rework_rate":                reworkRate,
		"p95_wait_seconds":           p95WaitSeconds,
		"tokens": map[string]any{
			"uncached_input": uncached, "cache_read": cacheRead, "cache_write": cacheWrite, "output": output,
		},
		"tokens_per_verified_task": tokensPerTask,
		"stale_context_incidents":  0,
		"conflict_incidents":       0,
		"by_assurance":             byAssuranceOut,
		"fairness_groups":          fairnessOut,
	}, nil
}

var _ = pgx.ErrNoRows
