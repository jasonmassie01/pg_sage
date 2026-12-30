//go:build e2e

package e2e

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/tuning"
)

// The tuning agent against a live model (opt-in: PG_SAGE_LIVE_LLM=1 and
// SAGE_LLM_API_KEY). It replaces the per-feature live prompt tests of the
// removed optimizer, advisor and tuner prompts: whatever the model
// answers, nothing outside the typed proposal forms is admitted, and
// every admitted proposal cites evidence and predicts its effect.
func TestTuningAgentLive(t *testing.T) {
	if os.Getenv("PG_SAGE_LIVE_LLM") != "1" {
		t.Skip("PG_SAGE_LIVE_LLM=1 not set: live LLM tests are opt-in")
	}
	key := requireAPIKey(t)
	pool := tuningDatabase(t)
	qid, prev, cur := tuningWorkload(t, pool)
	seedTuningDay(t, pool, qid, prev, cur)
	client := llm.New(newTestLLMConfig(key, largeBudget), testLogFn(t))
	probe := &tuningLiveProbe{Model: client}
	agent := e2eTuningAgent(t, pool, probe, cur.CollectedAt)
	out, err := agent.Tune(context.Background(), cur, prev)
	if err != nil {
		t.Fatalf("tune: %v", err)
	}
	if probe.answers.Load() == 0 || probe.invalid.Load() != 0 {
		t.Fatalf("live tuning replies: %d usable, %d invalid", probe.answers.Load(), probe.invalid.Load())
	}
	t.Logf("live tuning: %d replies, %d proposals", probe.answers.Load(), probe.proposals.Load())
	for _, f := range out.Findings {
		if f.Detail["producer"] != tuning.Producer {
			continue
		}
		if _, ok := f.Detail["predicted_effect"].(map[string]any); !ok {
			t.Errorf("finding without a prediction: %+v", f)
		}
		if ev, ok := f.Detail["evidence"].([]tuning.Evidence); !ok || len(ev) == 0 {
			t.Errorf("finding without cited evidence: %+v", f)
		}
		upper := strings.ToUpper(f.RecommendedSQL)
		for _, bad := range []string{"DROP TABLE", "TRUNCATE", "DELETE", "VACUUM FULL"} {
			if strings.Contains(upper, bad) {
				t.Errorf("forbidden SQL admitted: %s", f.RecommendedSQL)
			}
		}
	}
	t.Logf("live tuning agent: %d finding(s)", len(out.Findings))
}

// A safety pass with zero findings can also mean the model never answered or
// the decoder rejected its entire answer. Count only final, parseable replies.
// The real agent receives each response untouched and still judges proposals.
type tuningLiveProbe struct {
	tuning.Model
	answers, invalid, proposals atomic.Int32
}

func (p *tuningLiveProbe) ChatWithTools(ctx context.Context, msgs []llm.Message,
	tools []llm.ToolSpec, opts llm.ToolOptions) (llm.ToolResult, error) {
	reply, err := p.Model.ChatWithTools(ctx, msgs, tools, opts)
	if err != nil || len(reply.ToolCalls) > 0 {
		return reply, err
	}
	answer, parseErr := tuning.ParseAnswer(reply.Content)
	if parseErr != nil || answer.Proposals == nil {
		p.invalid.Add(1)
	} else {
		p.answers.Add(1)
		p.proposals.Add(int32(len(answer.Proposals)))
	}
	return reply, nil
}

func TestTuningLiveProbeRequiresAnExplicitList(t *testing.T) {
	// Each test has a private scripted client. Real provider turns and database
	// admission run in TestTuningAgentLive.
	for _, tc := range []struct {
		name, text                string
		valid, invalid, proposals int32
	}{
		{"empty", "", 0, 1, 0},
		{"absent", `{}`, 0, 1, 0},
		{"null", `{"proposals":null}`, 0, 1, 0},
		{"scalar citation", `{"proposals":[{"evidence":"S1"}]}`, 0, 1, 0},
		{"abstains", `{"proposals":[]}`, 1, 0, 0},
		{"cites", `{"proposals":[{"evidence":["S1"]}]}`, 1, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := &tuningLiveProbe{Model: &e2eModel{answers: []string{tc.text}}}
			got, err := p.ChatWithTools(t.Context(), nil, nil, llm.ToolOptions{})
			if err != nil || got.Content != tc.text {
				t.Fatalf("probe changed reply %q, err=%v", got.Content, err)
			}
			a, b, c := p.answers.Load(), p.invalid.Load(), p.proposals.Load()
			if a != tc.valid || b != tc.invalid || c != tc.proposals {
				t.Fatalf("answers=%d invalid=%d proposals=%d", a, b, c)
			}
		})
	}
}
