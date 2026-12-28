package service

import (
	"context"
	"math"

	"github.com/context-broker/context-broker/internal/domain"
)

type savingsGroupView struct {
	Policy                string  `json:"policy"`
	VerifiedTasks         int     `json:"verified_tasks"`
	FailedTasks           int     `json:"failed_tasks"`
	TotalTokens           int     `json:"total_tokens"`
	TokensPerVerifiedTask any     `json:"tokens_per_verified_task"`
	TotalCostUSD          float64 `json:"total_cost_usd"`
	CostPerVerifiedTask   any     `json:"cost_per_verified_task_usd"`
	PassRate              any     `json:"pass_rate"`
}

func savingsGroupFromExperiment(g *experimentGroup) savingsGroupView {
	total := 0
	for _, v := range g.Tokens {
		total += v
	}
	return savingsGroupView{
		Policy: g.Policy, VerifiedTasks: g.VerifiedTasks, FailedTasks: g.FailedTasks,
		TotalTokens: total, TokensPerVerifiedTask: g.TokensPerVerifiedTask,
		TotalCostUSD: g.TotalCostUSD, CostPerVerifiedTask: g.CostPerVerifiedTask, PassRate: g.PassRate,
	}
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round6(v float64) float64 { return math.Round(v*1_000_000) / 1_000_000 }

// GetSavingsSummary compares the context policy (treatment) with the baseline
// policy (control) over the requested window and reports how many tokens and
// dollars per verified task were saved (or lost, if negative). It reuses the
// same grouping as GetExperimentSummary, so numbers match
// GET /v1/metrics/experiments.
//
// "Saved" is only reported when both context and baseline have at least one
// verified task in the window; otherwise available=false with stable reason
// codes (NO_CONTEXT_DATA / NO_BASELINE_DATA) and null saved fields. Total
// estimates apply the per-task delta to the number of context verified tasks,
// i.e. "what would this same workload have cost on the baseline policy".
func (s *Service) GetSavingsSummary(ctx context.Context, workspaceID string, query map[string]string) (map[string]any, error) {
	summary, err := s.GetExperimentSummary(ctx, workspaceID, query)
	if err != nil {
		return nil, err
	}
	groups, _ := summary["groups"].([]experimentGroup)
	var ctxGroup, baseGroup *experimentGroup
	for i := range groups {
		switch groups[i].Policy {
		case "context":
			ctxGroup = &groups[i]
		case "baseline":
			baseGroup = &groups[i]
		}
	}
	treatment := savingsGroupView{Policy: "context"}
	control := savingsGroupView{Policy: "baseline"}
	if ctxGroup != nil {
		treatment = savingsGroupFromExperiment(ctxGroup)
	}
	if baseGroup != nil {
		control = savingsGroupFromExperiment(baseGroup)
	}
	reasons := []string{}
	if ctxGroup == nil || ctxGroup.VerifiedTasks == 0 {
		reasons = append(reasons, "NO_CONTEXT_DATA")
	}
	if baseGroup == nil || baseGroup.VerifiedTasks == 0 {
		reasons = append(reasons, "NO_BASELINE_DATA")
	}
	available := len(reasons) == 0
	saved := map[string]any{
		"tokens_per_task":          nil,
		"tokens_per_task_pct":      nil,
		"estimated_total_tokens":   nil,
		"cost_per_task_usd":        nil,
		"cost_per_task_pct":        nil,
		"estimated_total_cost_usd": nil,
	}
	if available {
		ctxTokens, _ := numericValue(ctxGroup.TokensPerVerifiedTask)
		baseTokens, _ := numericValue(baseGroup.TokensPerVerifiedTask)
		savedTokens := int(math.Round(baseTokens - ctxTokens))
		var tokensPct any
		if baseTokens > 0 {
			tokensPct = round2((baseTokens - ctxTokens) / baseTokens * 100)
		}
		saved["tokens_per_task"] = savedTokens
		saved["tokens_per_task_pct"] = tokensPct
		saved["estimated_total_tokens"] = savedTokens * ctxGroup.VerifiedTasks

		ctxCost, _ := numericValue(ctxGroup.CostPerVerifiedTask)
		baseCost, _ := numericValue(baseGroup.CostPerVerifiedTask)
		var costPct any
		if baseCost > 0 {
			costPct = round2((baseCost - ctxCost) / baseCost * 100)
		}
		savedCost := round6(baseCost - ctxCost)
		saved["cost_per_task_usd"] = savedCost
		saved["cost_per_task_pct"] = costPct
		saved["estimated_total_cost_usd"] = domain.RoundUSD((baseCost - ctxCost) * float64(ctxGroup.VerifiedTasks))
	}
	return map[string]any{
		"from":         summary["from"],
		"to":           summary["to"],
		"available":    available,
		"reason_codes": reasons,
		"treatment":    treatment,
		"control":      control,
		"saved":        saved,
		"method":       "saved = baseline - context; per-task deltas from verified tasks in window; total estimate applies the delta to context verified_tasks",
	}, nil
}
