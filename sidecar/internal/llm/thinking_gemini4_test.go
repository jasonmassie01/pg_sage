package llm

import (
	"errors"
	"testing"
)

// The classifier is stateless. Existing budget tests cover concurrent reservations.
func TestGemini4ThinkingFamily(t *testing.T) {
	for model, want := range map[string]bool{
		"gemini-4-neon": true, " Google/GEMINI-4-ARGON ": true,
		"models/gemini-4-hydrogen": true, "gemini-4": true,
		"gemini-40": false, "gemini-4x": false, "local-gemini-4-neon": false,
		"gemini-4-neon/other": false, "gemini-2.0-flash": false, "": false,
	} {
		if got := IsThinkingModel(model); got != want {
			t.Errorf("IsThinkingModel(%q) = %t, want %t", model, got, want)
		}
	}
}

// Neon returned empty length-limited answers at the 64, 256 and 1024 token caps.
// Reserve the same headroom as Gemini 3, but reconcile only reported usage.
func TestGemini4ChatCapAndUsage(t *testing.T) {
	for requested, want := range map[int]int{
		64: 16448, 256: 16640, 1024: 17408, 0: 32768,
	} {
		srv, requests := finishServer(t, "PostgreSQL database", "stop")
		c := modelClient(srv.URL, "gemini-4-neon", want)
		got, err := c.ChatResult(t.Context(), "Assistant", "What is PostgreSQL?", requested)
		if err != nil || got.Content != "PostgreSQL database" || got.Truncated ||
			got.Tokens != 500 || c.TokensUsedToday() != 500 {
			t.Fatalf("requested=%d result=%+v err=%v used=%d", requested, got, err,
				c.TokensUsedToday())
		}
		if len(*requests) != 1 || numField(t, (*requests)[0], "max_tokens") != want {
			t.Errorf("requested=%d want max_tokens=%d, sent %+v", requested, want, *requests)
		}
	}
}

func TestGemini4RefusesInsufficientBudgetBeforeSending(t *testing.T) {
	srv, requests := finishServer(t, "unexpected", "stop")
	c := modelClient(srv.URL, "gemini-4-neon", 16384+64-1)
	got, err := c.ChatResult(t.Context(), "Assistant", "Greet me.", 64)
	if !errors.Is(err, ErrBudgetExhausted) || got.Tokens != 0 || c.TokensUsedToday() != 0 ||
		len(*requests) != 0 {
		t.Fatalf("result=%+v err=%v used=%d sent=%d", got, err, c.TokensUsedToday(), len(*requests))
	}
}

func TestGemini4EmptyLengthRemainsChargedOnce(t *testing.T) {
	srv, requests := finishServer(t, "", "length")
	c := modelClient(srv.URL, "gemini-4-neon", 20000)
	got, err := c.ChatResult(t.Context(), "Assistant", "Greet me.", 64)
	if !errors.Is(err, ErrEmptyResponse) || got.FinishReason != "length" || !got.Truncated ||
		got.Tokens != 500 || c.TokensUsedToday() != 500 || len(*requests) != 1 {
		t.Fatalf("result=%+v err=%v used=%d sent=%d", got, err, c.TokensUsedToday(), len(*requests))
	}
}

func TestGemini4ExplicitToolCaps(t *testing.T) {
	opts := ToolOptions{MaxTokens: 256, ReasoningTokens: 2048}
	if got := toolMaxTokens("gemini-4-neon", opts); got != 2304 {
		t.Errorf("explicit reasoning allowance produced %d tokens, want 2304", got)
	}
	opts = ToolOptions{MaxTokens: 256, IncludeReasoningInMax: true}
	if got := toolMaxTokens("gemini-4-neon", opts); got != 256 {
		t.Errorf("explicit total cap produced %d tokens, want 256", got)
	}
}
