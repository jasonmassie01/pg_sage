package modelpass

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/pg-sage/sidecar/internal/llm"
)

func TestReviewOutputLimitDigestAndScope(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		err          error
		mark         bool
	}{
		{"blank truncated", "length", fmt.Errorf("reply: %w", llm.ErrEmptyResponse), true},
		{"empty stop", "stop", llm.ErrEmptyResponse, false},
		{"unspecified", "", llm.ErrEmptyResponse, false},
		{"different case", "LENGTH", llm.ErrEmptyResponse, false},
		{"provider error", "length", llm.ErrRateLimited, false},
		{"other failure", "length", llm.ErrMalformedToolCall, false},
		{"prose", "length", errors.New("empty response (finish_reason=length)"), false},
		{"misleading prose", "stop", fmt.Errorf("%w: finish_reason=length",
			llm.ErrEmptyResponse), false},
		{"usable", "length", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &scripted{reply: func(n int, _ []llm.Message) (llm.ToolResult, error) {
				if n == 0 && tc.err != nil {
					return llm.ToolResult{FinishReason: tc.reason, Tokens: 8,
						PromptTokens: 3, CompletionTokens: 5, ReasoningTokens: 5}, tc.err
				}
				return llm.ToolResult{FinishReason: tc.reason, Content: "ok"}, nil
			}}
			r := &recorder{inner: m, providerHash: "pin", limit: 100}
			checkLimitTurns(t, r, tc.err, tc.mark)
			if tc.err != nil && r.usage != (usage{prompt: 3, completion: 5, reasoning: 5}) {
				t.Fatalf("missing or repeated billed usage: %+v", r.usage)
			}
			next := &recorder{inner: m, providerHash: "pin", limit: 100}
			checkLimitTurns(t, next, nil, false)
			if m.count() != 6 {
				t.Fatalf("recorder made %d calls for six turns", m.count())
			}
		})
	}
}

func checkLimitTurns(t *testing.T, r *recorder, first error, mark bool) {
	t.Helper()
	// Golden digest from the previous recorder for an identical ordinary turn.
	const original = "909d48d576cb2aec0f0e13745a66134c1a4c1643d4c43f495f14affb4b97bbf9"
	for i := range 3 {
		res, err := r.ChatWithTools(t.Context(), nil, nil, llm.ToolOptions{MaxTokens: 17})
		if i == 0 && first != nil {
			if !errors.Is(err, first) || res.Tokens != 8 {
				t.Fatalf("first failure: %v, tokens=%d", err, res.Tokens)
			}
		} else if err != nil || res.Content != "ok" {
			t.Fatalf("turn %d result=%+v err=%v", i, res, err)
		}
	}
	if len(r.hashes) != 3 || r.hashes[0] != original ||
		(r.hashes[1] != original) != mark || r.hashes[1] != r.hashes[2] {
		t.Fatalf("wanted corrective marker=%t only on later turns: %v", mark, r.hashes)
	}
}

// Exercise the actual corrective step rather than simulating a retry in the transport.
type limitedReview struct{ turns []llm.ToolOptions }

func (m *limitedReview) ChatWithTools(_ context.Context, _ []llm.Message,
	_ []llm.ToolSpec, opts llm.ToolOptions) (llm.ToolResult, error) {
	m.turns = append(m.turns, opts)
	if len(m.turns) == 1 {
		return llm.ToolResult{FinishReason: "length", Tokens: 20,
			PromptTokens: 4, CompletionTokens: 16, ReasoningTokens: 16}, llm.ErrEmptyResponse
	}
	return native(answer{}), nil
}

func TestReviewOutputLimitCorrectiveStep(t *testing.T) {
	m := &limitedReview{}
	d := deps(m, nil)
	p, err := newPass(settings(1, "majority"), d, input(t, "db1"))
	if err != nil {
		t.Fatal(err)
	}
	o := runOnce(t.Context(), d, 1, RoleRank, p.rankConfig())
	if o.status != StatusDone || o.res.Final == nil || len(m.turns) != 2 || len(o.hashes) != 2 {
		t.Fatalf("status=%s reason=%q calls=%d", o.status, o.reason, len(m.turns))
	}
	if o.usage != (usage{prompt: 1004, completion: 216, reasoning: 16}) {
		t.Fatalf("incorrect billed usage: %+v", o.usage)
	}
	var hashes []string
	for _, opts := range m.turns {
		if !opts.IncludeReasoningInMax || opts.MaxTokens != d.Budget.StepTokens {
			t.Fatalf("cap changed: total=%t max=%d", opts.IncludeReasoningInMax, opts.MaxTokens)
		}
		h, err := promptDigest(nil, nil, opts)
		if err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, h)
	}
	if hashes[0] == hashes[1] {
		t.Fatal("corrective call missing its output-limit marker")
	}
}
