package modelpass

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// A large unrelated record precedes the only relevant index. Preserve the
// candidate's alias and its full observation without losing the first read.
func oversizedSeed(t *testing.T) *pass {
	t.Helper()
	in := input(t, "db1")
	in.Candidates = in.Candidates[:1]
	d := deps(always(answer{}), nil)
	d.Budget.MaxTokens = 100000 / 3
	d.Budget.StepTokens = 6000
	d.Budget.ReasoningPerCall = 450
	p, err := newPass(settings(3, "majority"), d, in)
	if err != nil {
		t.Fatal(err)
	}
	obs := p.seed[0]
	for _, e := range p.seed[1:] {
		if e.ID == "index/idx/public.t_a" {
			obs = e
		}
	}
	if obs.ID != "index/idx/public.t_a" {
		t.Fatal("missing fixture index")
	}
	p.seed = []agentloop.Evidence{
		p.seed[0],
		{ID: "other", Text: strings.Repeat("x", 200000)},
		{ID: "large", Text: strings.Repeat("x", 90000)},
		obs,
		{ID: "small", Text: "another small, complete record"},
	}
	return p
}

func TestLargeSeedLeavesRoomForReview(t *testing.T) {
	p := oversizedSeed(t)
	before := append([]agentloop.Evidence(nil), p.seed...)
	for _, proto := range []agentloop.Protocol{agentloop.ProtocolNative, agentloop.ProtocolJSON} {
		t.Run(string(proto), func(t *testing.T) {
			t.Parallel()
			q := *p
			q.d.Protocol = proto
			cfg := q.rankConfig()
			want := []agentloop.Evidence{before[0], before[3], before[4]}
			if !reflect.DeepEqual(cfg.Seed, want) || !reflect.DeepEqual(before, p.seed) {
				t.Fatalf("want candidate, its index and small complete fact, got %d entries", len(cfg.Seed))
			}
			if !strings.Contains(cfg.Task, "subset") || !strings.Contains(cfg.Task, "missing") {
				t.Error("reviewer cannot distinguish omitted facts from missing evidence")
			}
			cfg.Seed = nil
			if !reflect.DeepEqual(q.rankConfig().Seed, want) {
				t.Fatal("inconsistent aliases across independent runs")
			}
		})
	}
}

// Use the actual loop to check admission and evidence aliases. No provider is called.
func TestLargeSeedAdmitsReview(t *testing.T) {
	p := oversizedSeed(t)
	a := answer{Ranking: []rankItem{{CandidateID: p.in.Candidates[0].ID, Rank: 1, Decision: "keep",
		Claims: []agentloop.Claim{claim("public.t_a had 0 scans", "E2")}}}}
	p.d.Model = always(a)
	o := runOnce(t.Context(), p.d, 1, RoleRank, p.rankConfig())
	if o.status != StatusDone || o.res.Evidence["E2"].ID != "index/idx/public.t_a" ||
		o.res.Transcript.ModelCalls != 1 || o.res.Transcript.Tokens <= 0 {
		t.Fatalf("status %s, stop %s, aliases %d", o.status, o.res.Transcript.Stop, len(o.res.Evidence))
	}
}

func TestLargeSeedPriorityAndLimits(t *testing.T) {
	p := oversizedSeed(t)
	p.seed[1].Text = strings.Repeat("x", 22000)
	p.seed[2].Text = strings.Repeat("x", 22000)
	p.seed[3].Text += strings.Repeat(" ", 15000)
	cfg := p.rankConfig()
	if len(cfg.Seed) != 3 || cfg.Seed[1].ID != p.seed[3].ID || cfg.Seed[2].ID != "small" {
		t.Fatal("unrelated evidence displaced the candidate observation")
	}
	p.d.Budget.MaxTokens = 1
	if got := p.rankConfig().Seed; len(got) != 1 || got[0].ID != p.seed[0].ID {
		t.Fatal("tight budget must preserve the candidate prefix for normal budget enforcement")
	}
	p.seed = p.seed[:1]
	if got := p.rankConfig(); len(got.Seed) != 1 || strings.Contains(got.Task, "subset") {
		t.Fatal("candidate-only pass spuriously marked truncated")
	}
	p.in.Candidates = nil
	p.in.Discovery = true
	p.seed = nil
	if got := p.rankConfig(); len(got.Seed) != 0 || !strings.Contains(got.System, "empty ranking") {
		t.Fatal("empty discovery seed changed the submission contract")
	}
}
