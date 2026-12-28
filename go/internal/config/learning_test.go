package config

import "testing"

func TestParseLearnedPSuccess(t *testing.T) {
	cfg, err := ParseLearnedPSuccess("", 8, 10)
	if err != nil || cfg.Mode != LearnedPSuccessOff || cfg.PriorStrength != 8 || cfg.MinSamples != 10 {
		t.Fatalf("defaults=%+v err=%v", cfg, err)
	}
	cfg, err = ParseLearnedPSuccess("blend", 4, 20)
	if err != nil || cfg.Mode != LearnedPSuccessBlend || cfg.PriorStrength != 4 || cfg.MinSamples != 20 {
		t.Fatalf("blend=%+v err=%v", cfg, err)
	}
	bad := []struct {
		mode  string
		prior float64
		min   int
	}{
		{"bogus", 8, 10}, {"blend", 0, 10}, {"blend", 8, 0}, {"blend", 10001, 10},
	}
	for i, tc := range bad {
		if _, err := ParseLearnedPSuccess(tc.mode, tc.prior, tc.min); err == nil {
			t.Fatalf("case %d: expected error for %+v", i, tc)
		}
	}
}
