package api

import (
	"github.com/pg-sage/sidecar/internal/config"
	"testing"
)

func TestConnectionChoicesDoNotReuseStoredKey(t *testing.T) {
	old := config.LLMConfig{APIKey: "previous", Endpoint: "https://service.example/v1"}
	for _, tc := range []struct{ id, url, key, model, problem string }{
		{"local", "http://127.0.0.1:11434/v1", "", "m", ""},
		{"other", "https://other.example/v1", "", "m", "key_missing"},
		{"other", "http://example.org/v1", "candidate", "m", "address_plain_http"},
		{"openai", "", "new", "", "model_missing"},
		{"openai", "https://other.example/v1", "new", "m", "address_blocked"},
		{"invalid", "", "", "m", "provider_unknown"},
	} {
		req := aiRequest{Provider: tc.id, Endpoint: tc.url, Key: tc.key, Model: tc.model}
		next, code := req.candidate(old)
		if code != tc.problem || next.APIKey == "previous" || code == "" && !next.Ready() {
			t.Errorf("%s %s: got %q, ready %v", tc.id, tc.url, code, next.Ready())
		}
	}
}

func TestAIEditBodyMustPinGeneration(t *testing.T) {
	for _, body := range []string{"", "null", "[]", "{}",
		`{"expected_generation":2,"Expected_Generation":1}`,
		`{"expected_generation":0,"surprise":"x"}`,
		`{"expected_generation":null}`, `{"expected_generation":0}{}`} {
		if _, ok := decodeAI([]byte(body), true); ok {
			t.Errorf("accepted %q", body)
		}
	}
	got, ok := decodeAI([]byte(`{"expected_generation":0,"daily_tokens":0}`), true)
	if !ok || got.Daily == nil || *got.Daily != 0 {
		t.Fatal("lost explicit unlimited setting")
	}
}
