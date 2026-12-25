package config

import "testing"

// Match startup guidance to the same live readiness test used for every call.
func TestReadinessAndSetupAgree(t *testing.T) {
	for _, tc := range []struct {
		endpoint, key, model string
		ready                bool
	}{
		{"http://127.0.0.1:1234/v1", "", "local", true},
		{"http://10.0.0.5:8000/v1", "", "local", true},
		{"https://api.example.org/v1", "", "x", false},
		{"https://api.example.org/v1", "example", "", false},
		{"https://api.example.org/v1", "example", "x", true},
		{"http://localhost:11434/v1", "", " ", false},
		{"", "", "local", false},
	} {
		c := DefaultConfig()
		c.LLM.Endpoint, c.LLM.APIKey, c.LLM.Model = tc.endpoint, tc.key, tc.model
		if c.LLM.Ready() != tc.ready || (c.LLMSetupNotice() == "") != tc.ready {
			t.Errorf("%s: ready %v notice %q", tc.endpoint, c.LLM.Ready(), c.LLMSetupNotice())
		}
	}
}
