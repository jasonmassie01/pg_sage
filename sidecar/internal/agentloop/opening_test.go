package agentloop

import "testing"

// Estimation does not call a provider, read a database or reserve a budget.
func TestOpeningEstimateMatchesAgentRequest(t *testing.T) {
	for _, proto := range []Protocol{ProtocolNative, ProtocolAuto, ProtocolJSON} {
		t.Run(string(proto), func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig()
			cfg.Protocol = proto
			cfg.Budget.ReasoningPerCall = 400
			r := newRun(nil, cfg)
			specs, _ := r.request(false)
			got := cfg.OpeningTokens()
			if got != r.estimate(specs) || got <= cfg.Budget.StepTokens+400 {
				t.Fatalf("opening cost %d, actual %d", got, r.estimate(specs))
			}
			cfg.Seed = nil
			if cfg.OpeningTokens() >= got {
				t.Error("removing evidence did not reduce cost")
			}
			cfg.Budget.ReasoningPerCall = 0
			if cfg.OpeningTokens() >= got-400 {
				t.Error("reasoning allowance not released")
			}
		})
	}
}
