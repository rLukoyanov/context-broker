package config

import "fmt"

// LearnedPSuccessConfig controls the optional empirical p_success model
// (FR-59). Mode "off" (default) keeps the rule-based scoring v0 untouched;
// mode "blend" shrinks the empirical success rate toward the rule-based prior
// for buckets with at least MinSamples historical task outcomes.
type LearnedPSuccessConfig struct {
	Mode          string
	PriorStrength float64
	MinSamples    int
}

const (
	LearnedPSuccessOff   = "off"
	LearnedPSuccessBlend = "blend"
)

func ParseLearnedPSuccess(mode string, priorStrength float64, minSamples int) (LearnedPSuccessConfig, error) {
	if mode == "" {
		mode = LearnedPSuccessOff
	}
	if mode != LearnedPSuccessOff && mode != LearnedPSuccessBlend {
		return LearnedPSuccessConfig{}, fmt.Errorf("CB_LEARNED_PSUCCESS must be off or blend, got %q", mode)
	}
	if priorStrength <= 0 || priorStrength > 10000 {
		return LearnedPSuccessConfig{}, fmt.Errorf("CB_LEARNED_PSUCCESS_PRIOR must be between 0 and 10000, got %v", priorStrength)
	}
	if minSamples < 1 || minSamples > 10_000_000 {
		return LearnedPSuccessConfig{}, fmt.Errorf("CB_LEARNED_PSUCCESS_MIN_SAMPLES must be between 1 and 10000000, got %d", minSamples)
	}
	return LearnedPSuccessConfig{Mode: mode, PriorStrength: priorStrength, MinSamples: minSamples}, nil
}
