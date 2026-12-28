package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"time"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

type experimentDecisions struct {
	Leased  int `json:"leased"`
	NoTask  int `json:"no_task"`
	Preview int `json:"preview"`
}

type experimentShadowStats struct {
	RecommendationDecisions int `json:"recommendation_decisions"`
	Agreements              int `json:"agreements"`
	Disagreements           int `json:"disagreements"`
	AgreementRate           any `json:"agreement_rate"`
	RecommendedTasksTotal   int `json:"recommended_tasks_total"`
	RecommendedTasksDone    int `json:"recommended_tasks_done"`
	SelectedTasksTotal      int `json:"selected_tasks_total"`
	SelectedTasksDone       int `json:"selected_tasks_done"`
}

type experimentGroup struct {
	Policy                string                `json:"policy"`
	Sessions              int                   `json:"sessions"`
	VerifiedTasks         int                   `json:"verified_tasks"`
	FailedTasks           int                   `json:"failed_tasks"`
	TotalCostUSD          float64               `json:"total_cost_usd"`
	CostPerVerifiedTask   any                   `json:"cost_per_verified_task_usd"`
	PassRate              any                   `json:"pass_rate"`
	ReworkRate            any                   `json:"rework_rate"`
	P95WaitSeconds        any                   `json:"p95_wait_seconds"`
	Tokens                map[string]int        `json:"tokens"`
	TokensPerVerifiedTask any                   `json:"tokens_per_verified_task"`
	Decisions             experimentDecisions   `json:"decisions"`
	Shadow                experimentShadowStats `json:"shadow"`
}

// GetExperimentSummary compares experiment groups (session scheduler_policy:
// context, baseline, shadow) over the same window. It answers "does the
// context-aware scheduler actually reduce cost per verified task compared to
// the priority/FIFO baseline?" and "in shadow mode, how often would context
// policy have chosen a different task, and were those recommendations done?".
//
// Task metrics (CVT, pass/rework rate, wait p95, tokens) are grouped by the
// session that produced the task's latest lease (the session that executed or
// failed it). Decisions and shadow agreement are grouped by the session's
// policy directly. The pool_id filter applies to task metrics, not to decision
// counts (decisions are recorded per session, before a task is chosen).
func (s *Service) GetExperimentSummary(ctx context.Context, workspaceID string, query map[string]string) (map[string]any, error) {
	fromRaw, toRaw := query["from"], query["to"]
	from, err1 := time.Parse(time.RFC3339, fromRaw)
	to, err2 := time.Parse(time.RFC3339, toRaw)
	if fromRaw == "" || toRaw == "" || err1 != nil || err2 != nil || !from.Before(to) {
		return nil, apperr.Validation("from and to must be valid timestamps with from < to", nil)
	}
	from, to = from.UTC(), to.UTC()
	poolID := query["pool_id"]

	params := []any{workspaceID, from, to}
	poolClause := ""
	if poolID != "" {
		params = append(params, poolID)
		poolClause = " AND pool_id = $4"
	}

	// Sessions per policy (all sessions, including closed ones, determine group size).
	sessionCounts := map[string]int{}
	sessionRows, err := s.DB.Query(ctx, `SELECT scheduler_policy, COUNT(*) FROM sessions WHERE workspace_id=$1 GROUP BY scheduler_policy`, workspaceID)
	if err != nil {
		return nil, err
	}
	for sessionRows.Next() {
		var policy string
		var n int
		if err := sessionRows.Scan(&policy, &n); err != nil {
			sessionRows.Close()
			return nil, err
		}
		sessionCounts[normalizeExperimentPolicy(policy)] = n
	}
	err = sessionRows.Err()
	sessionRows.Close()
	if err != nil {
		return nil, err
	}

	// Done tasks in window.
	doneRows, err := s.DB.Query(ctx, `SELECT `+taskCols+` FROM tasks
		WHERE workspace_id=$1 AND status='done' AND completed_at >= $2 AND completed_at < $3`+poolClause, params...)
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

	// Failed task IDs in window.
	failedRows, err := s.DB.Query(ctx, `SELECT id FROM tasks
		WHERE workspace_id=$1 AND status='failed' AND failed_at >= $2 AND failed_at < $3`+poolClause, params...)
	if err != nil {
		return nil, err
	}
	var failedIDs []string
	for failedRows.Next() {
		var id string
		if err := failedRows.Scan(&id); err != nil {
			failedRows.Close()
			return nil, err
		}
		failedIDs = append(failedIDs, id)
	}
	err = failedRows.Err()
	failedRows.Close()
	if err != nil {
		return nil, err
	}

	// Latest lease session policy per task (who executed/failed the task).
	allTaskIDs := make([]string, 0, len(doneTasks)+len(failedIDs))
	doneIDs := make([]string, 0, len(doneTasks))
	for _, t := range doneTasks {
		allTaskIDs = append(allTaskIDs, t.ID)
		doneIDs = append(doneIDs, t.ID)
	}
	allTaskIDs = append(allTaskIDs, failedIDs...)
	taskPolicy := map[string]string{}
	if len(allTaskIDs) > 0 {
		rows, err := s.DB.Query(ctx, `SELECT DISTINCT ON (l.task_id) l.task_id, COALESCE(s.scheduler_policy, 'context')
			FROM leases l JOIN sessions s ON s.id = l.session_id
			WHERE l.workspace_id=$1 AND l.task_id = ANY($2::text[])
			ORDER BY l.task_id, l.acquired_at DESC, l.id DESC`, workspaceID, allTaskIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var taskID, policy string
			if err := rows.Scan(&taskID, &policy); err != nil {
				rows.Close()
				return nil, err
			}
			taskPolicy[taskID] = normalizeExperimentPolicy(policy)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}

	// Usage and wait per done task.
	usageByTask := map[string]usageAgg{}
	if len(doneIDs) > 0 {
		rows, err := s.DB.Query(ctx, `SELECT task_id,
			COALESCE(SUM(uncached_input_tokens),0)::bigint,
			COALESCE(SUM(cache_read_input_tokens),0)::bigint,
			COALESCE(SUM(cache_write_input_tokens),0)::bigint,
			COALESCE(SUM(output_tokens),0)::bigint,
			COALESCE(SUM(cost_usd),0)::float8
			FROM usage_records
			WHERE workspace_id=$1 AND task_id = ANY($2::text[])
			GROUP BY task_id`, workspaceID, doneIDs)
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
	if len(doneIDs) > 0 {
		rows, err := s.DB.Query(ctx, `SELECT task_id, wait_ms FROM leases
			WHERE workspace_id=$1 AND task_id = ANY($2::text[])`, workspaceID, doneIDs)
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
			if waitMS != nil {
				waitsByTask[taskID] = append(waitsByTask[taskID], float64(*waitMS))
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}

	// Decision counts per policy.
	decisionsByPolicy := map[string]*experimentDecisions{}
	decRows, err := s.DB.Query(ctx, `SELECT COALESCE(s.scheduler_policy, 'context'),
		COUNT(*) FILTER (WHERE d.result='leased'),
		COUNT(*) FILTER (WHERE d.result='no_task'),
		COUNT(*) FILTER (WHERE d.result='preview')
		FROM decisions d JOIN sessions s ON s.id = d.session_id
		WHERE d.workspace_id=$1 AND d.created_at >= $2 AND d.created_at < $3
		GROUP BY 1`, workspaceID, from, to)
	if err != nil {
		return nil, err
	}
	for decRows.Next() {
		var policy string
		var d experimentDecisions
		if err := decRows.Scan(&policy, &d.Leased, &d.NoTask, &d.Preview); err != nil {
			decRows.Close()
			return nil, err
		}
		decisionsByPolicy[normalizeExperimentPolicy(policy)] = &d
	}
	err = decRows.Err()
	decRows.Close()
	if err != nil {
		return nil, err
	}

	// Shadow recommendation quality per policy.
	type policyShadow struct {
		recDecisions  int
		agreements    int
		disagreements int
		recommended   map[string]bool
		selected      map[string]bool
	}
	shadowByPolicy := map[string]*policyShadow{}
	ensureShadow := func(policy string) *policyShadow {
		ps := shadowByPolicy[policy]
		if ps == nil {
			ps = &policyShadow{recommended: map[string]bool{}, selected: map[string]bool{}}
			shadowByPolicy[policy] = ps
		}
		return ps
	}
	recRows, err := s.DB.Query(ctx, `SELECT COALESCE(s.scheduler_policy, 'context'),
		d.recommendation->>'task_id', d.selected_task_id
		FROM decisions d JOIN sessions s ON s.id = d.session_id
		WHERE d.workspace_id=$1 AND d.created_at >= $2 AND d.created_at < $3
		  AND d.recommendation IS NOT NULL`, workspaceID, from, to)
	if err != nil {
		return nil, err
	}
	for recRows.Next() {
		var policy string
		var recTaskID *string
		var selectedTaskID *string
		if err := recRows.Scan(&policy, &recTaskID, &selectedTaskID); err != nil {
			recRows.Close()
			return nil, err
		}
		ps := ensureShadow(normalizeExperimentPolicy(policy))
		ps.recDecisions++
		rec := ""
		if recTaskID != nil {
			rec = *recTaskID
		}
		sel := ""
		if selectedTaskID != nil {
			sel = *selectedTaskID
		}
		if rec != "" {
			ps.recommended[rec] = true
		}
		if sel != "" {
			ps.selected[sel] = true
		}
		if rec != "" && sel != "" {
			if rec == sel {
				ps.agreements++
			} else {
				ps.disagreements++
			}
		}
	}
	err = recRows.Err()
	recRows.Close()
	if err != nil {
		return nil, err
	}

	// Status of tasks referenced by shadow recommendations/decisions.
	shadowTaskIDs := map[string]bool{}
	for _, ps := range shadowByPolicy {
		for id := range ps.recommended {
			shadowTaskIDs[id] = true
		}
		for id := range ps.selected {
			shadowTaskIDs[id] = true
		}
	}
	taskStatus := map[string]string{}
	if len(shadowTaskIDs) > 0 {
		ids := make([]string, 0, len(shadowTaskIDs))
		for id := range shadowTaskIDs {
			ids = append(ids, id)
		}
		rows, err := s.DB.Query(ctx, `SELECT id, status FROM tasks WHERE workspace_id=$1 AND id = ANY($2::text[])`, workspaceID, ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, status string
			if err := rows.Scan(&id, &status); err != nil {
				rows.Close()
				return nil, err
			}
			taskStatus[id] = status
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}

	// Build groups in stable order.
	type groupAccum struct {
		verified   int
		failed     int
		cost       float64
		uncached   int
		cacheRead  int
		cacheWrite int
		output     int
		reworked   int
		waits      []float64
	}
	accByPolicy := map[string]*groupAccum{}
	for _, p := range []string{"context", "baseline", "shadow"} {
		accByPolicy[p] = &groupAccum{}
	}
	for _, t := range doneTasks {
		policy := taskPolicy[t.ID]
		if policy == "" {
			policy = "context"
		}
		acc := accByPolicy[policy]
		if acc == nil {
			acc = &groupAccum{}
			accByPolicy[policy] = acc
		}
		acc.verified++
		if t.AttemptsStarted > 1 {
			acc.reworked++
		}
		u := usageByTask[t.ID]
		acc.cost += u.cost
		acc.uncached += u.uncached
		acc.cacheRead += u.cacheRead
		acc.cacheWrite += u.cacheWrite
		acc.output += u.output
		acc.waits = append(acc.waits, waitsByTask[t.ID]...)
	}
	for _, id := range failedIDs {
		policy := taskPolicy[id]
		if policy == "" {
			policy = "context"
		}
		acc := accByPolicy[policy]
		if acc == nil {
			acc = &groupAccum{}
			accByPolicy[policy] = acc
		}
		acc.failed++
	}

	policies := []string{"context", "baseline", "shadow"}
	for p := range accByPolicy {
		if p != "context" && p != "baseline" && p != "shadow" {
			policies = append(policies, p)
		}
	}
	groups := make([]experimentGroup, 0, len(policies))
	for _, policy := range policies {
		acc := accByPolicy[policy]
		if acc == nil {
			acc = &groupAccum{}
		}
		g := experimentGroup{
			Policy: policy, Sessions: sessionCounts[policy], VerifiedTasks: acc.verified, FailedTasks: acc.failed,
			TotalCostUSD: domain.RoundUSD(acc.cost),
			Tokens: map[string]int{
				"uncached_input": acc.uncached, "cache_read": acc.cacheRead, "cache_write": acc.cacheWrite, "output": acc.output,
			},
		}
		if acc.verified > 0 {
			g.CostPerVerifiedTask = domain.RoundUSD(acc.cost / float64(acc.verified))
			g.ReworkRate = round4(float64(acc.reworked) / float64(acc.verified))
			totalTokens := acc.uncached + acc.cacheRead + acc.cacheWrite + acc.output
			g.TokensPerVerifiedTask = int(math.Round(float64(totalTokens) / float64(acc.verified)))
		}
		if terminal := acc.verified + acc.failed; terminal > 0 {
			g.PassRate = round4(float64(acc.verified) / float64(terminal))
		}
		if wp := p95(acc.waits); wp != nil {
			g.P95WaitSeconds = round3(*wp / 1000)
		}
		if d := decisionsByPolicy[policy]; d != nil {
			g.Decisions = *d
		}
		ps := shadowByPolicy[policy]
		if ps == nil {
			ps = &policyShadow{recommended: map[string]bool{}, selected: map[string]bool{}}
		}
		sh := experimentShadowStats{
			RecommendationDecisions: ps.recDecisions, Agreements: ps.agreements, Disagreements: ps.disagreements,
			RecommendedTasksTotal: len(ps.recommended), SelectedTasksTotal: len(ps.selected),
		}
		if ps.recDecisions > 0 {
			sh.AgreementRate = round4(float64(ps.agreements) / float64(ps.recDecisions))
		}
		for id := range ps.recommended {
			if taskStatus[id] == domain.StatusDone {
				sh.RecommendedTasksDone++
			}
		}
		for id := range ps.selected {
			if taskStatus[id] == domain.StatusDone {
				sh.SelectedTasksDone++
			}
		}
		g.Shadow = sh
		groups = append(groups, g)
	}

	return map[string]any{
		"from": from.Format(time.RFC3339Nano), "to": to.Format(time.RFC3339Nano), "groups": groups,
	}, nil
}

func normalizeExperimentPolicy(policy string) string {
	switch policy {
	case "baseline", "shadow":
		return policy
	default:
		return "context"
	}
}

// experimentBucket maps a session id to a deterministic bucket in [0, 1) so
// auto-assignment is reproducible and independent of process restarts.
func experimentBucket(sessionID string) float64 {
	sum := sha256.Sum256([]byte(sessionID + ":ab-experiment"))
	return float64(binary.BigEndian.Uint64(sum[:8])) / float64(math.MaxUint64)
}

func numericValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func safeRatio(treatment, control float64) (ratio float64, display float64) {
	switch {
	case control > 0:
		ratio = treatment / control
	case treatment > 0:
		return math.Inf(1), 999
	default:
		return 0, 0
	}
	if math.IsInf(ratio, 0) || math.IsNaN(ratio) {
		return ratio, 999
	}
	return ratio, math.Round(ratio*1_000_000) / 1_000_000
}

// EvaluateExperimentGuardrails compares treatment vs control metrics over the
// configured window and reports whether new auto-assigned sessions may still
// enter treatment. It is also called before every auto treatment assignment;
// a breach immediately routes new sessions to the control policy.
func (s *Service) EvaluateExperimentGuardrails(ctx context.Context, workspaceID string) (map[string]any, error) {
	exp := s.Cfg.Experiment
	out := map[string]any{
		"enabled": exp.Enabled, "control_policy": exp.ControlPolicy, "treatment_policy": exp.TreatmentPolicy,
		"treatment_share": exp.TreatmentShare, "window_hours": exp.WindowHours,
	}
	if !exp.Enabled {
		out["allowed"] = false
		out["status"] = "disabled"
		out["breached"] = []string{}
		out["checks"] = []any{}
		return out, nil
	}
	now := s.now()
	from := now.Add(-time.Duration(exp.WindowHours) * time.Hour)
	summary, err := s.GetExperimentSummary(ctx, workspaceID, map[string]string{
		"from": from.Format(time.RFC3339Nano), "to": now.Format(time.RFC3339Nano),
	})
	if err != nil {
		return nil, err
	}
	groups, _ := summary["groups"].([]experimentGroup)
	var control, treatment experimentGroup
	for _, g := range groups {
		switch g.Policy {
		case exp.ControlPolicy:
			control = g
		case exp.TreatmentPolicy:
			treatment = g
		}
	}

	gr := exp.Guardrails
	checks := []map[string]any{}
	breached := []string{}
	minTasks := gr.MinVerifiedTasks
	collecting := treatment.VerifiedTasks < minTasks || control.VerifiedTasks < minTasks
	checks = append(checks, map[string]any{
		"name": "min_verified_tasks", "passed": !collecting, "threshold": minTasks,
		"treatment": treatment.VerifiedTasks, "control": control.VerifiedTasks,
	})
	status := "collecting"
	allowed := true
	if !collecting {
		status = "ok"

		tCVT, _ := numericValue(treatment.CostPerVerifiedTask)
		cCVT, _ := numericValue(control.CostPerVerifiedTask)
		cvtRatio, cvtDisplay := safeRatio(tCVT, cCVT)
		cvtPass := cvtRatio <= *gr.MaxCVTRatio
		checks = append(checks, map[string]any{
			"name": "max_cvt_ratio", "passed": cvtPass, "threshold": *gr.MaxCVTRatio,
			"value": cvtDisplay, "treatment": domain.RoundUSD(tCVT), "control": domain.RoundUSD(cCVT),
		})
		if !cvtPass {
			breached = append(breached, "max_cvt_ratio")
		}

		tPass, _ := numericValue(treatment.PassRate)
		cPass, _ := numericValue(control.PassRate)
		passDelta := math.Round((tPass-cPass)*10_000) / 10_000
		passOK := passDelta >= *gr.MinPassRateDelta
		checks = append(checks, map[string]any{
			"name": "min_pass_rate_delta", "passed": passOK, "threshold": *gr.MinPassRateDelta,
			"value": passDelta, "treatment": tPass, "control": cPass,
		})
		if !passOK {
			breached = append(breached, "min_pass_rate_delta")
		}

		tWait, _ := numericValue(treatment.P95WaitSeconds)
		cWait, _ := numericValue(control.P95WaitSeconds)
		waitRatio, waitDisplay := safeRatio(tWait, cWait)
		waitPass := waitRatio <= *gr.MaxP95WaitRatio
		checks = append(checks, map[string]any{
			"name": "max_p95_wait_ratio", "passed": waitPass, "threshold": *gr.MaxP95WaitRatio,
			"value": waitDisplay, "treatment": tWait, "control": cWait,
		})
		if !waitPass {
			breached = append(breached, "max_p95_wait_ratio")
		}

		if len(breached) > 0 {
			status = "guardrail_breached"
			allowed = false
		}
	}

	out["allowed"] = allowed
	out["status"] = status
	out["breached"] = breached
	out["checks"] = checks
	out["from"] = from.UTC().Format(time.RFC3339Nano)
	out["to"] = now.UTC().Format(time.RFC3339Nano)
	groupSummary := func(g experimentGroup) map[string]any {
		return map[string]any{
			"verified_tasks": g.VerifiedTasks, "failed_tasks": g.FailedTasks,
			"cost_per_verified_task_usd": g.CostPerVerifiedTask, "pass_rate": g.PassRate,
			"p95_wait_seconds": g.P95WaitSeconds,
		}
	}
	out["metrics"] = map[string]any{"control": groupSummary(control), "treatment": groupSummary(treatment)}
	return out, nil
}

// GetExperimentStatus returns guardrail state plus how many sessions were
// created explicitly or by automatic assignment buckets.
func (s *Service) GetExperimentStatus(ctx context.Context, workspaceID string) (map[string]any, error) {
	out, err := s.EvaluateExperimentGuardrails(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	assignments := map[string]int{
		"explicit": 0, "auto_treatment": 0, "auto_control": 0, "auto_guardrail": 0, "handoff": 0,
	}
	rows, err := s.DB.Query(ctx, `SELECT assignment_source, COUNT(*) FROM sessions WHERE workspace_id=$1 GROUP BY assignment_source`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		var n int
		if err := rows.Scan(&source, &n); err != nil {
			return nil, err
		}
		assignments[source] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out["assignments"] = assignments
	return out, nil
}
