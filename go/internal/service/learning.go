package service

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/config"
)

// psuccessKey identifies a coarse feature bucket for the optional empirical
// p_success model: target pool, executing agent provider/model, and the number
// of context needs of the task (none / small 1-2 / large 3+). It is
// deliberately small and explainable rather than a black-box ranker: every
// bucket has an explicit sample count and shrinks toward the rule prior.
type psuccessKey struct {
	PoolID string
	Model  string
	Bucket string
}

type psuccessStat struct {
	Successes int
	Trials    int
}

type learnedSettings struct {
	Mode          string
	PriorStrength float64
	MinSamples    int
}

// effectiveLearnedSettings applies safe defaults for callers that construct
// config.Config directly (for example tests) without Load().
func effectiveLearnedSettings(cfg config.LearnedPSuccessConfig) learnedSettings {
	s := learnedSettings{Mode: cfg.Mode, PriorStrength: cfg.PriorStrength, MinSamples: cfg.MinSamples}
	if s.Mode == "" {
		s.Mode = config.LearnedPSuccessOff
	}
	if s.PriorStrength <= 0 {
		s.PriorStrength = 8
	}
	if s.MinSamples <= 0 {
		s.MinSamples = 10
	}
	return s
}

func contextNeedBucket(n int) string {
	switch {
	case n <= 0:
		return "none"
	case n <= 2:
		return "small"
	default:
		return "large"
	}
}

func agentModelKey(provider, model string) string {
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if provider == "" && model == "" {
		return "unknown"
	}
	return provider + "/" + model
}

// loadPSuccessStats aggregates historical task outcomes (done = success,
// failed = failure) by feature bucket. For each terminal task the session of
// its latest completed/failed lease supplies the agent model.
func loadPSuccessStats(ctx context.Context, q DBTX, workspaceID string, poolIDs []string) (map[psuccessKey]psuccessStat, error) {
	out := map[psuccessKey]psuccessStat{}
	query := `WITH outcomes AS (
		SELECT t.id, t.pool_id, t.status,
		       CASE WHEN jsonb_typeof(t.context_needs) = 'array' THEN jsonb_array_length(t.context_needs) ELSE 0 END AS need_count,
		       COALESCE(s.agent->>'provider', '') AS provider,
		       COALESCE(s.agent->>'model', '') AS model,
		       ROW_NUMBER() OVER (PARTITION BY t.id ORDER BY l.acquired_at DESC, l.id DESC) AS rn
		FROM tasks t
		JOIN leases l ON l.task_id = t.id AND l.workspace_id = t.workspace_id AND l.status IN ('completed', 'failed')
		JOIN sessions s ON s.id = l.session_id AND s.workspace_id = t.workspace_id
		WHERE t.workspace_id = $1 AND t.status IN ('done', 'failed')`
	args := []any{workspaceID}
	if len(poolIDs) > 0 {
		query += ` AND t.pool_id = ANY($2::text[])`
		args = append(args, poolIDs)
	}
	query += `)
		SELECT pool_id, provider, model, need_count,
		       COUNT(*) FILTER (WHERE status = 'done') AS successes,
		       COUNT(*) AS trials
		FROM outcomes WHERE rn = 1
		GROUP BY 1, 2, 3, 4
		ORDER BY 1, 2, 3, 4`
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var poolID, provider, model string
		var needCount int
		var successes, trials int64
		if err := rows.Scan(&poolID, &provider, &model, &needCount, &successes, &trials); err != nil {
			return nil, err
		}
		out[psuccessKey{PoolID: poolID, Model: agentModelKey(provider, model), Bucket: contextNeedBucket(needCount)}] = psuccessStat{
			Successes: int(successes), Trials: int(trials),
		}
	}
	return out, rows.Err()
}

// GetPSuccessModel returns the empirical p_success buckets and the active
// model settings. It is read-only and works even when the model is off, so an
// operator can inspect sample counts before enabling blend mode.
func (s *Service) GetPSuccessModel(ctx context.Context, workspaceID, poolID string) (map[string]any, error) {
	poolID = strings.TrimSpace(poolID)
	if len(poolID) > 1000 {
		return nil, apperr.Validation("pool_id must be at most 1000 chars", nil)
	}
	var poolIDs []string
	if poolID != "" {
		poolIDs = []string{poolID}
	}
	stats, err := loadPSuccessStats(ctx, s.DB, workspaceID, poolIDs)
	if err != nil {
		return nil, err
	}
	settings := effectiveLearnedSettings(s.Cfg.LearnedPSuccess)
	type bucketOut struct {
		poolID    string
		model     string
		bucket    string
		successes int
		trials    int
	}
	rowsOut := make([]bucketOut, 0, len(stats))
	for key, stat := range stats {
		rowsOut = append(rowsOut, bucketOut{poolID: key.PoolID, model: key.Model, bucket: key.Bucket, successes: stat.Successes, trials: stat.Trials})
	}
	// Deterministic order independent of map iteration.
	sort.Slice(rowsOut, func(i, j int) bool {
		a, b := rowsOut[i], rowsOut[j]
		if a.poolID != b.poolID {
			return a.poolID < b.poolID
		}
		if a.model != b.model {
			return a.model < b.model
		}
		return a.bucket < b.bucket
	})
	buckets := make([]map[string]any, 0, len(rowsOut))
	for _, b := range rowsOut {
		empirical := 0.0
		if b.trials > 0 {
			empirical = math.Round(float64(b.successes)/float64(b.trials)*10_000) / 10_000
		}
		buckets = append(buckets, map[string]any{
			"pool_id": b.poolID, "model": b.model, "context_bucket": b.bucket,
			"successes": b.successes, "trials": b.trials,
			"empirical_success_rate": empirical,
			"eligible":               b.trials >= settings.MinSamples,
		})
	}
	return map[string]any{
		"generated_at":   s.now().UTC().Format(time.RFC3339Nano),
		"mode":           settings.Mode,
		"prior_strength": settings.PriorStrength,
		"min_samples":    settings.MinSamples,
		"buckets":        buckets,
	}, nil
}
