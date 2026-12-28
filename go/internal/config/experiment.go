package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

// GuardrailConfig holds thresholds for the automatic A/B experiment. Once both
// control and treatment have at least MinVerifiedTasks verified tasks in the
// experiment window, a breached guardrail stops assigning new auto sessions to
// the treatment policy (they fall back to control).
type GuardrailConfig struct {
	MinVerifiedTasks int      `json:"min_verified_tasks"`
	MaxCVTRatio      *float64 `json:"max_cvt_ratio,omitempty"`
	MinPassRateDelta *float64 `json:"min_pass_rate_delta,omitempty"`
	MaxP95WaitRatio  *float64 `json:"max_p95_wait_ratio,omitempty"`
}

// ExperimentConfig configures automatic A/B assignment on session creation
// (scheduler_policy="auto"). It is loaded from CB_EXPERIMENT_CONFIG JSON.
type ExperimentConfig struct {
	Enabled         bool            `json:"enabled"`
	ControlPolicy   string          `json:"control_policy,omitempty"`   // baseline (default)
	TreatmentPolicy string          `json:"treatment_policy,omitempty"` // context (default)
	TreatmentShare  float64         `json:"treatment_share,omitempty"`  // 0.5 default
	WindowHours     int             `json:"window_hours,omitempty"`     // 168 default (7 days)
	Guardrails      GuardrailConfig `json:"guardrails,omitempty"`
}

func floatPtr(v float64) *float64 { return &v }

// ParseExperiment parses CB_EXPERIMENT_CONFIG (empty means disabled defaults).
func ParseExperiment(raw string) (ExperimentConfig, error) {
	var exp ExperimentConfig
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &exp); err != nil {
			return exp, fmt.Errorf("parse CB_EXPERIMENT_CONFIG: %w", err)
		}
	}
	return NormalizeExperiment(exp)
}

// NormalizeExperiment applies defaults and validates an ExperimentConfig.
func NormalizeExperiment(exp ExperimentConfig) (ExperimentConfig, error) {
	if exp.ControlPolicy == "" {
		exp.ControlPolicy = "baseline"
	}
	if exp.TreatmentPolicy == "" {
		exp.TreatmentPolicy = "context"
	}
	if exp.ControlPolicy != "baseline" && exp.ControlPolicy != "context" {
		return exp, fmt.Errorf("experiment control_policy must be baseline or context")
	}
	if exp.TreatmentPolicy != "baseline" && exp.TreatmentPolicy != "context" {
		return exp, fmt.Errorf("experiment treatment_policy must be baseline or context")
	}
	if exp.ControlPolicy == exp.TreatmentPolicy {
		return exp, fmt.Errorf("experiment control_policy and treatment_policy must differ")
	}
	if exp.TreatmentShare == 0 {
		exp.TreatmentShare = 0.5
	}
	if exp.TreatmentShare < 0 || exp.TreatmentShare > 1 {
		return exp, fmt.Errorf("experiment treatment_share must be between 0 and 1")
	}
	if exp.WindowHours == 0 {
		exp.WindowHours = 168
	}
	if exp.WindowHours < 1 || exp.WindowHours > 8760 {
		return exp, fmt.Errorf("experiment window_hours must be between 1 and 8760")
	}
	g := &exp.Guardrails
	if g.MinVerifiedTasks == 0 {
		g.MinVerifiedTasks = 10
	}
	if g.MinVerifiedTasks < 0 || g.MinVerifiedTasks > 1_000_000 {
		return exp, fmt.Errorf("experiment guardrails.min_verified_tasks is out of range")
	}
	if g.MaxCVTRatio == nil {
		g.MaxCVTRatio = floatPtr(1.0)
	}
	if *g.MaxCVTRatio <= 0 {
		return exp, fmt.Errorf("experiment guardrails.max_cvt_ratio must be > 0")
	}
	if g.MinPassRateDelta == nil {
		g.MinPassRateDelta = floatPtr(-0.05)
	}
	if *g.MinPassRateDelta < -1 || *g.MinPassRateDelta > 1 {
		return exp, fmt.Errorf("experiment guardrails.min_pass_rate_delta must be between -1 and 1")
	}
	if g.MaxP95WaitRatio == nil {
		g.MaxP95WaitRatio = floatPtr(1.5)
	}
	if *g.MaxP95WaitRatio <= 0 {
		return exp, fmt.Errorf("experiment guardrails.max_p95_wait_ratio must be > 0")
	}
	return exp, nil
}
