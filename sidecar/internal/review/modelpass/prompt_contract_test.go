package modelpass

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/llm"
)

// Exercise the same boundary as rankConfig and refuteRun, including a discovery
// followed by refutation. No model or database is needed to render either prompt.
func TestReviewOutputContractByRole(t *testing.T) {
	if PromptVersion != "review-03a/8" {
		t.Errorf("wrong ranking prompt provenance %q", PromptVersion)
	}
	for _, tc := range []struct {
		name      string
		discovery bool
		final     string
	}{
		{"ranking", false, finalName},
		{"discovery", true, finalName},
		{"refutation", false, refuteName},
		{"refutation after discovery", true, refuteName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := &pass{in: Input{Discovery: tc.discovery}}
			cfg := p.rankConfig()
			if tc.final == refuteName {
				cfg = p.config("", agentloop.Final{Name: refuteName, Parameters: refuteSchema})
				if strings.Contains(cfg.System, finalName) ||
					!strings.Contains(cfg.System, "last turn for "+refuteName) {
					t.Errorf("refutation prompt directs the wrong submission: %s", cfg.System)
				}
			} else if strings.Contains(cfg.System, refuteName) {
				t.Error("refutation tool leaked into a review prompt")
			}
			if cfg.Final.Name != tc.final || cfg.MaxClaims != 5 {
				t.Errorf("submission %q, claim limit %d", cfg.Final.Name, cfg.MaxClaims)
			}
			checkReviewOutputGuidance(t, cfg.System)
		})
	}
}

func checkReviewOutputGuidance(t *testing.T, prompt string) {
	t.Helper()
	for _, rule := range []string{
		"qualitative", "title, kind, target, rationale", "report text, attack and argument",
		"digits", "query IDs", "durations", "aliases", "candidate_id", "rank",
		"evidence_ids", "fact paths", "up to five distinct", "comparable", "abstain",
		"zero", "null", "surveyed", "cause", "index/idx/", "size_bytes", "predictions",
		"seeded evidence first", "repeat", "one or two short", "baseline", "one metric",
		"Never change or approve",
	} {
		if !strings.Contains(prompt, rule) {
			t.Errorf("missing answer guidance %q", rule)
		}
	}
	if !strings.HasSuffix(prompt, llm.UntrustedDataRule) {
		t.Error("untrusted evidence rule must conclude every review system prompt")
	}
}

// Check each output example against the real grounding rule and a synthetic observation.
// A copied fact path, a missing citation and a value borrowed from another metric must fail.
func TestReviewPromptExamplesGroundAgainstCitedEvidence(t *testing.T) {
	prompt := (&pass{}).systemPrompt()
	c := checker{evidence: map[string]agentloop.Evidence{
		"E1": {ID: "index/idx/public.idx", Text: `index/idx/public.idx ` +
			`{"id":"index/idx/public.idx","schema":"public","index":"idx",` +
			`"scans":0,"size_bytes":8192}`, Values: []string{"0", "8192"}},
		"E2": comparisonEvidence("probe_1", pairReceipt),
		"E3": {ID: "review/1/2/regression", Text: `{"prior_ms":null,"recent_ms":8}`},
	}}
	for _, tc := range []struct{ text, alias string }{
		{"public.idx had 0 scans", "E1"},
		{"public.idx is 8192 bytes", "E1"},
		{"Time per call increased between comparable windows.", "E2"},
		{"These observations lack a comparable prior window.", "E3"},
	} {
		if !strings.Contains(prompt, tc.text) {
			t.Errorf("missing worked example %q", tc.text)
		}
		got := c.claims([]agentloop.Claim{claim(tc.text, tc.alias)})
		if len(got) != 1 || got[0].Text != tc.text || len(got[0].Aliases) != 1 ||
			got[0].Aliases[0] != tc.alias {
			t.Errorf("grounding %q returned %+v, drops %+v", tc.text, got, c.dropped)
		}
	}
	bad := []agentloop.Claim{
		claim("public.idx had 0 scans", "index/idx/public.idx"),
		claim("public.idx had 0 scans"),
		claim("public.idx had 8192 scans", "E1"),
	}
	if got := c.claims(bad); len(got) != 0 || len(c.dropped) != len(bad) {
		t.Errorf("invalid claims survived: %+v, drops %+v", got, c.dropped)
	}
}
