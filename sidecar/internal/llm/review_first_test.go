package llm

import (
	"encoding/json"
	"errors"
	"testing"
)

// Decode the per-request marker on the previous client too. It ignored
// the field and spent an entire turn thinking before requesting low.
func firstReviewOptions(t *testing.T) ToolOptions {
	t.Helper()
	opts := ToolOptions{MaxTokens: 256, IncludeReasoningInMax: true}
	if err := json.Unmarshal([]byte(`{"ReviewTools":true}`), &opts); err != nil {
		t.Fatal(err)
	}
	return opts
}

func TestCarbonReviewFirstWire(t *testing.T) {
	const model, url, review = "gemini-4-carbon", carbonReviewURL, PurposeReview
	for _, tc := range []struct {
		name, model, endpoint, purpose, effort, want string
	}{
		{"automatic", model, url, review, "auto", "low"},
		{"default", model, url, review, "", "low"},
		{"explicit none", model, url, review, "none", "none"},
		{"explicit high", model, url, review, "high", "high"},
		{"explicit medium", model, url, review, "medium", "medium"},
		{"omit", model, url, review, "omit", ""},
		{"neon", "gemini-4-neon", url, review, "auto", ""},
		{"alias", "models/" + model, url, review, "auto", ""},
		{"suffix", model + "-preview", url, review, "auto", ""},
		{"query", model, url + "?x=1", review, "auto", ""},
		{"path", model, url + "/proxy", review, "auto", ""},
		{"proxy", model, "https://proxy.invalid/v1", review, "auto", ""},
		{"general", model, url, "", "auto", ""},
		{"other task", model, url, "query_tuning", "auto", ""},
		{"no tools", model, url, review, "auto", ""},
		{"no total cap", model, url, review, "auto", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, requests := carbonWireClient(t, tc.model, tc.endpoint, tc.effort)
			opts, tools := firstReviewOptions(t), evidenceTools
			if tc.name == "no tools" {
				tools = nil
			}
			if tc.name == "no total cap" {
				opts.IncludeReasoningInMax = false
			}
			ctx := WithPurpose(t.Context(), tc.purpose)
			checkCarbonTurn(t, ctx, c, requests, tools, opts, tc.want)
		})
	}
}

func TestCarbonReviewFirstBilling(t *testing.T) {
	c, requests := carbonWireClient(t, "gemini-4-carbon", carbonReviewURL, "auto")
	ctx := WithPurpose(t.Context(), PurposeReview)
	_, pin := c.ToolProfile()
	opts := firstReviewOptions(t)
	opts.ProviderHash = "stale"
	if _, err := c.ChatWithTools(ctx, userMsgs(), evidenceTools, opts); !errors.Is(err,
		ErrLLMDisabled) || len(*requests) != 0 {
		t.Fatalf("stale profile: %v dispatches=%d", err, len(*requests))
	}
	opts.ProviderHash = pin
	opts.Budget = &ledgerBudget{limit: 1}
	if _, err := c.ChatWithTools(ctx, userMsgs(), evidenceTools, opts); !errors.Is(err,
		ErrBudgetExhausted) || len(*requests) != 0 {
		t.Fatalf("budget: %v dispatches=%d", err, len(*requests))
	}
	b := &ledgerBudget{limit: 10000}
	opts.Budget = b
	ordinary := ToolOptions{MaxTokens: 256, IncludeReasoningInMax: true, Budget: b}
	checkCarbonTurn(t, ctx, c, requests, evidenceTools, ordinary, "")
	checkCarbonTurn(t, ctx, c, requests, evidenceTools, opts, "low")
	checkCarbonTurn(t, ctx, c, requests, evidenceTools, ordinary, "")
	_, after := c.ToolProfile()
	if net, _ := b.snapshot(); net != 93 || c.TokensUsedToday() != 93 || pin != after {
		t.Fatalf("charge=%d daily=%d changed profile=%t", net, c.TokensUsedToday(), pin != after)
	}
}
