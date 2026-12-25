package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

const carbonReviewURL = "https://generativelanguage.googleapis.com/v1beta/openai"

// Decode a synthetic corrective turn so this wire test can also run against
// the old client, which ignores the new marker.
func correctiveToolOptions(t *testing.T) ToolOptions {
	t.Helper()
	opts := ToolOptions{MaxTokens: 256, IncludeReasoningInMax: true}
	if err := json.Unmarshal([]byte(`{"AfterOutputLimit":true}`), &opts); err != nil {
		t.Fatal(err)
	}
	return opts
}

func carbonWireClient(t *testing.T, model, endpoint, effort string) (*Client, *[]toolChatRequest) {
	t.Helper()
	cfg := config.LLMConfig{Enabled: true, Endpoint: endpoint, APIKey: t.Name(), Model: model,
		ToolReasoningEffort: effort, TimeoutSeconds: 5, TokenBudgetDaily: 100000}
	c := New(&cfg, noopLog)
	var requests []toolChatRequest
	c.httpClient.Transport = auditRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var req toolChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		requests = append(requests, req)
		const ok = `{"choices":[{"message":{"content":"ok"}}],"usage":{"total_tokens":31}}`
		return &http.Response{StatusCode: 200, Request: r,
			Body: io.NopCloser(strings.NewReader(ok))}, nil
	})
	return c, &requests
}

func TestCarbonOutputLimitWire(t *testing.T) {
	const model = "gemini-4-carbon"
	const url = carbonReviewURL
	const review = PurposeReview
	for _, tc := range []struct {
		name, model, endpoint, purpose, effort, want string
	}{
		{"default", model, url, review, "", "low"},
		{"auto", model, url, review, "auto", "low"},
		{"explicit none", model, url, review, "none", "none"},
		{"explicit low", model, url, review, "low", "low"},
		{"explicit medium", model, url, review, "medium", "medium"},
		{"explicit high", model, url, review, "high", "high"},
		{"omit", model, url, review, "omit", ""},
		{"no purpose", model, url, "", "", ""},
		{"other purpose", model, url, "query_tuning", "", ""},
		{"other model", "gemini-4-neon", url, review, "", ""},
		{"alias", "models/" + model, url, review, "", ""},
		{"suffix", model + "-snapshot", url, review, "", ""},
		{"proxy", model, "https://proxy.invalid/v1beta/openai", review, "", ""},
		{"other path", model, url + "/proxy", review, "", ""},
		{"query", model, url + "?x=1", review, "", ""},
		{"no tools", model, url, review, "", ""},
		{"no total cap", model, url, review, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, requests := carbonWireClient(t, tc.model, tc.endpoint, tc.effort)
			opts, tools := correctiveToolOptions(t), evidenceTools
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

func checkCarbonTurn(t *testing.T, ctx context.Context, c *Client, requests *[]toolChatRequest,
	tools []ToolSpec, opts ToolOptions, want string) {
	t.Helper()
	model, pin := c.ToolProfile()
	opts.ProviderHash = pin
	count := len(*requests)
	res, err := c.ChatWithTools(ctx, userMsgs(), tools, opts)
	if err != nil || res.Content != "ok" || res.Tokens != 31 || len(*requests) != count+1 {
		t.Fatalf("reply=%+v err=%v dispatches=%d", res, err, len(*requests)-count)
	}
	req := (*requests)[count]
	if req.Model != model || req.ReasoningEffort != want || len(req.Tools) != len(tools) {
		t.Fatalf("model=%s effort=%q tools=%d, want effort=%q", req.Model,
			req.ReasoningEffort, len(req.Tools), want)
	}
	cap := 256
	if !opts.IncludeReasoningInMax {
		cap += 16384
	}
	if req.MaxTokens != cap || req.MaxCompletionTokens != 0 {
		t.Fatalf("changed cap: %d/%d, want %d", req.MaxTokens, req.MaxCompletionTokens, cap)
	}
}

func TestCarbonOutputLimitAdmissionAndIsolation(t *testing.T) {
	c, requests := carbonWireClient(t, "gemini-4-carbon", carbonReviewURL, "auto")
	ctx := WithPurpose(t.Context(), PurposeReview)
	_, pin := c.ToolProfile()
	opts := correctiveToolOptions(t)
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
	normal := ToolOptions{MaxTokens: 256, IncludeReasoningInMax: true, Budget: b}
	checkCarbonTurn(t, ctx, c, requests, evidenceTools, normal, "")
	checkCarbonTurn(t, ctx, c, requests, evidenceTools, opts, "low")
	checkCarbonTurn(t, ctx, c, requests, evidenceTools, normal, "")
	if _, got := c.ToolProfile(); got != pin {
		t.Fatal("transient effort changed the provider profile")
	}
	if net, _ := b.snapshot(); net != 93 || c.TokensUsedToday() != 93 {
		t.Fatalf("charge per call=%d daily=%d, want 93", net, c.TokensUsedToday())
	}
}
