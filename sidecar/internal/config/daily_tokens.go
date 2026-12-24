package config

import "fmt"

const dailyLimitKey = "llm.daily_tokens"

// selectDailyLimit keeps the existing derivation when an operator had
// configured older per-installation or per-client limits.
func (c *Config) selectDailyLimit() {
	l := &c.LLM
	l.UseDailyTokens = true
	if c.IsExplicit(dailyLimitKey) {
		return
	}
	for _, path := range []string{"llm.token_budget_daily", "llm.global_token_budget_daily",
		"llm.fleet_token_budget_daily", "llm.optimizer_llm.token_budget_daily",
		"llm.review_llm.token_budget_daily"} {
		if c.IsExplicit(path) {
			l.UseDailyTokens = false
			return
		}
	}
}

func (c *Config) validateDailyTokens() error {
	return CheckDailyTokens(c.LLM.DailyTokens)
}

// CheckDailyTokens applies the stored override contract to setup and file values too.
func CheckDailyTokens(n int) error {
	spec, ok := LookupKey(dailyLimitKey)
	if !ok {
		return fmt.Errorf("%s is missing from the settings registry", dailyLimitKey)
	}
	return spec.CheckOverride(float64(n))
}
