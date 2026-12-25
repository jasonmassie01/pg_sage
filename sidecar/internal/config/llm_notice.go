package config

import (
	"net"
	"net/url"
	"strings"
)

// LocalModelEndpoint allows keyless calls only for an explicit local address.
// Network admission is still enforced independently by the egress transport.
func LocalModelEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip := net.ParseIP(host)
	return host == "localhost" || ip.IsLoopback() || ip.IsPrivate()
}

func (c LLMConfig) Ready() bool {
	return c.Enabled && strings.TrimSpace(c.Endpoint) != "" && strings.TrimSpace(c.Model) != "" &&
		c.ValidateDatabricksApp() == nil && (strings.TrimSpace(c.APIKey) != "" ||
		c.Auth == "databricks" || LocalModelEndpoint(c.Endpoint))
}

// LLMSetupNotice returns the one-line startup notice for an LLM that is
// enabled (the default) but cannot reach a provider, or "" when there is
// nothing to say. The provider check mirrors llm.Client enablement:
// enabled with an endpoint, model and appropriate authentication. Without one every LLM-backed
// feature runs its deterministic path.
func (c *Config) LLMSetupNotice() string {
	if c == nil || !c.LLM.Enabled || c.LLM.Ready() {
		return ""
	}
	return "Set llm.endpoint and llm.model, plus llm.api_key (SAGE_LLM_API_KEY) for " +
		"a hosted service. Until then pg_sage runs deterministic checks only. " +
		"Set llm.enabled: false to turn AI features off."
}
