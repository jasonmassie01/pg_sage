package modelpass

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/report"
)

func reviewProvider(t *testing.T, revision string, cap int) (*llm.Client, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		var request struct {
			Max           int `json:"max_tokens"`
			MaxCompletion int `json:"max_completion_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil ||
			request.Max+request.MaxCompletion != cap {
			t.Errorf("wire cap %+v want %d, %v", request, cap, err)
		}
		args := `{"ranking":[],"hypotheses":[],"report":[]}`
		if n == 1 {
			args = "{"
		}
		fp := revision
		if revision == "mutable" && n > 1 {
			fp = "changed"
		}
		fn := map[string]string{"name": "submit_review", "arguments": args}
		call := map[string]any{"id": "answer", "type": "function", "function": fn}
		msg := map[string]any{"role": "assistant", "tool_calls": []any{call}}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": msg, "finish_reason": "tool_calls"}},
			"model":   "o3-pinned", "system_fingerprint": fp,
			"usage": map[string]int{"prompt_tokens": 400, "completion_tokens": 50, "total_tokens": 450},
		}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := config.LLMConfig{Enabled: true, Endpoint: srv.URL, Model: "o3", APIKey: t.Name(),
		TimeoutSeconds: 5, TokenBudgetDaily: 100000}
	return llm.New(&cfg, func(string, string, ...any) {}), &hits
}

func TestReviewWireCapAndBilledMalformedTurn(t *testing.T) {
	client, hits := reviewProvider(t, "stable", 500)
	store := &memStore{}
	d := deps(client, store)
	d.Budget.StepTokens = 500
	var trace Trace
	d.RecordTrace = func(_ context.Context, r Trace) error { trace = r; return nil }
	rep, err := Review(context.Background(), settings(1, "majority"), d, input(t, "db1"))
	runs := store.all()
	if err != nil || hits.Load() != 2 || rep.ModelPass != report.PassDone || len(runs) != 1 ||
		runs[0].TokensIn != 800 || runs[0].TokensOut != 100 || runs[0].Model != "o3" {
		t.Fatalf("billing or wire calls %d: %+v status=%s %v", hits.Load(), runs, rep.ModelPass, err)
	}
	b, err := json.Marshal(trace)
	if err != nil || len(trace.ProviderHash) != 64 || len(trace.RevisionHash) != 64 ||
		len(trace.Hashes) != 2 || trace.Model != "o3" || strings.Contains(string(b), t.Name()) ||
		strings.Contains(string(b), "http") || strings.Contains(string(b), "stable") {
		t.Fatalf("incomplete trace %+v %v", trace, err)
	}
}

func TestReviewStaleProviderAndWireAdmission(t *testing.T) {
	client, hits := reviewProvider(t, "stable", 100)
	d := Deps{Fallback: client, FallbackName: "fallback"}.SelectModel()
	if d.ModelName != "o3" || d.Model != client || len(d.ProviderHash) != 64 {
		t.Fatalf("wrong fallback pin: %q", d.ModelName)
	}
	rec := &recorder{inner: client, providerHash: d.ProviderHash, limit: 100}
	msgs := []llm.Message{{Role: "user", Content: "synthetic prompt"}}
	opts := llm.ToolOptions{MaxTokens: 100}
	_, err := rec.ChatWithTools(context.Background(), msgs, nil, opts)
	if !errors.Is(err, llm.ErrBudgetExhausted) || hits.Load() != 0 {
		t.Fatalf("serialized prompt not charged: %v hits=%d", err, hits.Load())
	}
	rec.limit = 10000
	rec.providerHash = strings.Repeat("0", 64)
	_, err = rec.ChatWithTools(context.Background(), msgs, nil, opts)
	if !errors.Is(err, llm.ErrLLMDisabled) || hits.Load() != 0 {
		t.Fatalf("stale provider reached the wire: %v hits=%d", err, hits.Load())
	}
}

func TestReviewRefusesProviderRevisionDrift(t *testing.T) {
	client, hits := reviewProvider(t, "mutable", 500)
	store := &memStore{}
	d := deps(client, store)
	d.Budget.StepTokens = 500
	rep, err := Review(context.Background(), settings(1, "majority"), d, input(t, "db1"))
	runs := store.all()
	if err != nil || rep.ModelPass != report.PassFailed || hits.Load() != 2 ||
		len(runs) != 1 || runs[0].Status != StatusFailed || runs[0].TokensIn != 800 ||
		runs[0].TokensOut != 100 {
		t.Fatalf("accepted changing revision: %+v %s %v", runs, rep.ModelPass, err)
	}
}

func TestReviewRefusesMixedSampleRevisions(t *testing.T) {
	// Consensus cannot combine samples from different provider revisions.
	for _, tc := range []struct {
		a, b       string
		consistent bool
	}{
		{"", "", true}, {"x", "x", true}, {"x", "y", false}, {"x", "", false},
	} {
		outcomes := []runOutcome{{status: StatusDone, revision: tc.a},
			{status: StatusDone, revision: tc.b}}
		if consistentRevisions(outcomes) != tc.consistent {
			t.Errorf("revision pair %+v", tc)
		}
	}
}
