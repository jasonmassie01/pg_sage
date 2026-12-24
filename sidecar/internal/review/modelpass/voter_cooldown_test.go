package modelpass

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// Exercise the real agent loop, client and default cooldown. All voters must
// receive the same opening prompt. A replay cannot bill the same votes twice.
func TestMajorityCooldownDistinctVoters(t *testing.T) {
	for _, tc := range []struct {
		name           string
		runs, parallel int
	}{
		{"production serial", config.DefaultReviewModelRuns, 1}, {"parallel", 5, 5}, {"single", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			c := voterClient(t, &hits)
			s := settings(tc.runs, "majority")
			in := input(t, "db1")
			store := &memStore{}
			d := deps(c, store)
			d.Parallel = tc.parallel
			var hashes []string
			d.RecordTrace = func(_ context.Context, tr Trace) error {
				hashes = append(hashes, tr.Hashes...)
				return nil
			}
			rep, err := Review(t.Context(), s, d, in)
			if err != nil || rep.ModelPass != report.PassDone || rep.RunsDone != tc.runs ||
				len(store.all()) != tc.runs || int(hits.Load()) != tc.runs ||
				len(hashes) != tc.runs || c.TokensUsedToday() != int64(tc.runs*450) {
				t.Fatalf("done=%d hits=%d hashes=%d billed=%d err=%v", rep.RunsDone, hits.Load(),
					len(hashes), c.TokensUsedToday(), err)
			}
			for _, h := range hashes {
				if h == "" || h != hashes[0] {
					t.Fatal("voter identity changed the prompt")
				}
			}
			d.Store = &memStore{}
			again, err := Review(t.Context(), s, d, in)
			if err != nil || again.ModelPass == report.PassDone || int(hits.Load()) != tc.runs ||
				c.TokensUsedToday() != int64(tc.runs*450) {
				t.Fatalf("replay status=%s hits=%d err=%v", again.ModelPass, hits.Load(), err)
			}
		})
	}
}

func voterClient(t *testing.T, hits *atomic.Int32) *llm.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v1beta/openai/chat/completions" {
			t.Error("incorrect chat endpoint")
		}
		w.Header().Set("Content-Type", "application/json")
		const reply = `{"model":"synthetic","usage":{"prompt_tokens":400,
            "completion_tokens":50,"total_tokens":450},"choices":[{"finish_reason":"tool_calls",
            "message":{"role":"assistant","tool_calls":[{"id":"answer","type":"function",
            "function":{"name":"submit_review",
            "arguments":"{\"ranking\":[],\"hypotheses\":[],\"report\":[]}"}}]}}]}`
		if _, err := io.WriteString(w, reply); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := config.LLMConfig{Enabled: true, Model: "gemini-4-carbon", APIKey: t.Name(),
		Endpoint: srv.URL + "/v1beta/openai/chat/completions/", TimeoutSeconds: 5,
		CooldownSeconds: config.DefaultLLMCooldownSeconds, TokenBudgetDaily: config.DefaultLLMTokenBudget}
	return llm.New(&cfg, func(string, string, ...any) {})
}
