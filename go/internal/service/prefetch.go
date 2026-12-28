package service

import (
	"context"
	"time"

	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/domain"
)

// PrefetchSession computes a read-only prefetch plan for a session: the most
// likely upcoming tasks after the current lease finishes plus the union of
// artifacts those tasks would need to read or refresh.
//
// Planning mode evaluates candidates without the session's active-lease
// capacity limits and ignores path locks held by the session itself, because
// the current task is expected to finish and release both before the next
// task is leased. Locks held by other sessions still apply. Nothing is leased,
// decided or mutated: the endpoint exists so a harness can warm its context
// cache before calling next_task.
func (s *Service) PrefetchSession(ctx context.Context, auth *Auth, sessionID string, limit int) (map[string]any, error) {
	if err := AssertSessionAccess(auth, sessionID); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 10 {
		return nil, apperr.Validation("limit must be between 1 and 10", nil)
	}
	sess, err := getSession(ctx, s.DB, auth.WorkspaceID, sessionID, false)
	if err != nil {
		return nil, err
	}
	now := s.now()
	ev, err := s.evaluate(ctx, s.DB, sess, nil, now, true)
	if err != nil {
		return nil, err
	}
	policy := normalizeSessionPolicy(sess.SchedulerPolicy)
	out := map[string]any{
		"generated_at":      now.UTC().Format(time.RFC3339Nano),
		"session_id":        sessionID,
		"scheduler_policy":  policy,
		"manifest_revision": ev.manifestRevision,
		"upcoming":          []map[string]any{},
		"prefetch":          []map[string]any{},
	}
	if ev.noTask != nil {
		reasons := ev.noTask.reasonCodes
		if reasons == nil {
			reasons = []string{}
		}
		out["result"] = "no_task"
		out["reason_codes"] = reasons
		return out, nil
	}
	if len(ev.ordered) == 0 {
		out["result"] = "no_task"
		out["reason_codes"] = []string{"NO_READY_TASKS"}
		return out, nil
	}
	out["result"] = "plan"

	n := limit
	if len(ev.ordered) < n {
		n = len(ev.ordered)
	}
	upcoming := make([]map[string]any, 0, n)
	prefetch := make([]map[string]any, 0)
	prefetchIndex := map[string]int{}
	addPrefetch := func(taskID string, item map[string]any) {
		key := item["artifact_id"].(string) + "|" + item["version"].(string) + "|" + item["action"].(string)
		if idx, ok := prefetchIndex[key]; ok {
			existing := prefetch[idx]
			if existing["necessity"] != "must" && item["necessity"] == "must" {
				existing["necessity"] = "must"
			}
			existing["for_task_ids"] = append(existing["for_task_ids"].([]string), taskID)
			return
		}
		item["for_task_ids"] = []string{taskID}
		prefetchIndex[key] = len(prefetch)
		prefetch = append(prefetch, item)
	}
	for i := 0; i < n; i++ {
		c := ev.ordered[i]
		delta := c.delta.Delta
		var estCost any
		if delta.EstimatedCostUSD != nil {
			estCost = *delta.EstimatedCostUSD
		}
		reasons := c.score.ReasonCodes
		if reasons == nil {
			reasons = []string{}
		}
		upcoming = append(upcoming, map[string]any{
			"task_id":                      c.task.ID,
			"title":                        c.task.Title,
			"pool_id":                      c.task.PoolID,
			"score":                        domain.RoundUSD(c.score.Score),
			"fallback":                     c.score.Fallback,
			"reason_codes":                 reasons,
			"estimated_new_context_tokens": c.delta.NewTokens,
			"estimated_cost_usd":           estCost,
			"context_delta":                delta,
		})
		for _, read := range delta.MustRead {
			addPrefetch(c.task.ID, map[string]any{
				"artifact_id": read.ArtifactID, "ref": read.Ref, "version": read.Version,
				"action": "read", "necessity": "must", "tokens": read.Tokens, "reason": read.Reason,
			})
		}
		for _, read := range delta.ShouldRead {
			addPrefetch(c.task.ID, map[string]any{
				"artifact_id": read.ArtifactID, "ref": read.Ref, "version": read.Version,
				"action": "read", "necessity": "should", "tokens": read.Tokens, "reason": read.Reason,
			})
		}
		for _, refresh := range delta.MustRefresh {
			addPrefetch(c.task.ID, map[string]any{
				"artifact_id": refresh.ArtifactID, "ref": refresh.Ref, "version": refresh.ToVersion,
				"from_version": refresh.FromVersion, "action": "refresh", "necessity": "must",
				"tokens": refresh.Tokens, "reason": refresh.Reason,
			})
		}
	}
	out["upcoming"] = upcoming
	out["prefetch"] = prefetch
	return out, nil
}
