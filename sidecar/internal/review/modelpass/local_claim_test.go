package modelpass

import (
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/review/report"
	"github.com/pg-sage/sidecar/internal/review/reviewtest"
)

func hashedReportInput(t *testing.T) (Input, *workpack.Pack, string) {
	t.Helper()
	in := Input{RunID: 7, Database: "db1", Candidates: fourDrops()[:2], Grade: testGrade()}
	x := &workpack.Indexes{ScansStatus: "ok"}
	for _, c := range in.Candidates {
		x.Indexes = append(x.Indexes, workpack.IndexFact{ID: c.EvidenceIDs[0],
			Schema: "public", Table: "orders", Index: strings.TrimPrefix(c.Target, "public."),
			Scans: 0, SizeBytes: 8192, Valid: true})
	}
	local, err := reviewtest.Build(reviewtest.Spec{Database: in.Database,
		Indexes: x, Window: reviewtest.Window(30)})
	if err != nil {
		t.Fatal(err)
	}
	in.Pack, err = workpack.ForModel(local, workpack.ModelOptions{
		HashIdentifiers: true, PseudonymKey: make([]byte, workpack.PseudonymKeyBytes),
	})
	if err != nil {
		t.Fatal(err)
	}
	name := newRenamer(in.Pack.Pseudonyms).hide("public.t_a")
	if strings.Contains(name, "public") || strings.HasSuffix(name, ".t_a") {
		t.Fatal("expected a masked index")
	}
	return in, local, name
}

// Real local and model packs, with a scripted response and in-memory run store.
// Resolve is the plan builder's local evidence check. No database is required.
func TestReview_HashedClaimsResolveLocallyAcrossReport(t *testing.T) {
	in, local, name := hashedReportInput(t)
	alias := aliasOf(t, in, "index/idx/"+name)
	claims := []agentloop.Claim{claim(name+" had 0 scans", alias)}
	a, b := in.Candidates[0].ID, in.Candidates[1].ID
	ans := answer{
		Ranking: []rankItem{{CandidateID: a, Decision: report.DecisionKeep, Rank: 1,
			Claims: claims}, {CandidateID: b, Decision: report.DecisionKeep, Rank: 2}},
		Links: []linkItem{{A: a, B: b, Relation: "related", Claims: claims}},
		Hypotheses: []hypothesis{{Title: "Check usage", Target: name,
			Kind: "advice", Claims: claims}},
		Report: []reportItem{{Dimension: "indexes", Text: "Review usage", Claims: claims}},
	}
	store := &memStore{}
	rep, err := Review(t.Context(), settings(1, "majority"), deps(always(ans), store), in)
	if err != nil || rep.ModelPass != report.PassDone || len(rep.Hypotheses) != 1 ||
		len(rep.Links) != 1 || len(rep.Ranked) != 2 || len(rep.Sections) != 1 {
		t.Fatalf("incomplete review, status %s, error %v", rep.ModelPass, err)
	}
	runs := store.all()
	if len(runs) != 1 || !strings.Contains(runs[0].RawOutput, name) ||
		strings.Contains(runs[0].RawOutput, "public.t_a") {
		t.Fatal("model record must retain the original masked submission")
	}
	if rep.Hypotheses[0].Target != "public.t_a" || rep.Ranked[1].Claims != nil {
		t.Fatal("expected local target and no invented claims")
	}
	for _, group := range [][]agentloop.Claim{rep.Hypotheses[0].Claims, rep.Ranked[0].Claims,
		rep.Sections[0].Claims, rep.Links[0].Claims} {
		if len(group) != 1 || group[0].Text != "public.t_a had 0 scans" ||
			!slices.Equal(group[0].EvidenceIDs, []string{"index/idx/public.t_a"}) ||
			!slices.Equal(group[0].Aliases, []string{alias}) {
			t.Fatalf("wrong report citation: %+v", group)
		}
		f, err := workpack.Resolve(local, group[0].EvidenceIDs[0])
		if err != nil || f.ID != "index/idx/public.t_a" {
			t.Fatalf("unresolved local citation: %v", err)
		}
	}
}

func TestCompose_PreservesOpaqueIDsAndSharedModelClaims(t *testing.T) {
	in, _, name := hashedReportInput(t)
	p, err := newPass(settings(1, "majority"), Deps{}, in)
	if err != nil {
		t.Fatal(err)
	}
	fact := "index/idx/" + name
	opaque := []string{"cand:" + name, "review/probe/" + name, fact + "_missing", ""}
	ids := append([]string{fact}, opaque...)
	claims := []agentloop.Claim{{Text: name, EvidenceIDs: ids, Aliases: []string{"E7"}}}
	m := merged{hypotheses: []report.Hypothesis{{Title: name, Target: name, Claims: claims}},
		links: []report.Link{{Claims: claims}}}
	for range 2 {
		t.Run("independent", func(t *testing.T) {
			t.Parallel()
			rep, err := p.compose(report.Report{}, passResult{merged: m})
			if err != nil || len(rep.Links) != 1 || len(rep.Hypotheses) != 1 {
				t.Fatalf("missing composed groups: %v", err)
			}
			h := rep.Hypotheses[0].Claims[0]
			want := append([]string{"index/idx/public.t_a"}, opaque...)
			if !slices.Equal(h.EvidenceIDs, want) || h.Text != "public.t_a" {
				t.Fatal("only an exact model pack ID should be translated")
			}
			h.Aliases[0], h.EvidenceIDs[0] = "changed", "changed"
			rep.Links[0].Claims[0].Text = "changed"
			if m.hypotheses[0].Target != name || claims[0].Text != name ||
				claims[0].Aliases[0] != "E7" || ids[0] != fact ||
				rep.Links[0].Claims[0].EvidenceIDs[0] != want[0] ||
				rep.Hypotheses[0].Claims[0].Text != "public.t_a" {
				t.Fatal("composing or editing a report changed a shared model value")
			}
		})
	}
}
