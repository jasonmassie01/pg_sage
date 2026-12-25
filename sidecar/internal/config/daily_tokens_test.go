package config

import "testing"

// Inputs are validated on both load and live updates. No mutable shared state.
func TestDailyTokensRangeAndUpgrade(t *testing.T) {
	for _, v := range []int{-1, 1, 49999, 50000001} {
		cfg := newDefaults()
		cfg.LLM.DailyTokens = v
		if err := cfg.validateDailyTokens(); err == nil {
			t.Errorf("accepted %d", v)
		}
	}
	for _, v := range []int{0, 50000, 500000, 50000000} {
		cfg := newDefaults()
		cfg.LLM.DailyTokens = v
		if err := cfg.validateDailyTokens(); err != nil {
			t.Errorf("%d: %v", v, err)
		}
	}
	c := newDefaults()
	c.selectDailyLimit()
	if !c.LLM.UseDailyTokens || c.LLM.DailyTokens != 500000 {
		t.Error("missing shared default")
	}
	c.markExplicit("llm.token_budget_daily")
	c.selectDailyLimit()
	if c.LLM.UseDailyTokens {
		t.Error("lost legacy allowance")
	}
	c.markExplicit("llm.daily_tokens")
	c.selectDailyLimit()
	if !c.LLM.UseDailyTokens {
		t.Error("migration key not applied")
	}
}
