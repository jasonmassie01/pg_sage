package modelpass

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/reviewtest"
)

// Use the actual model tier. A column named id must never rewrite the idx
// segment of an evidence ID. No database, clock or provider is involved.
func TestHashedIndexFactLinksCandidateToItsScope(t *testing.T) {
	const name = "orders_idx"
	local, err := reviewtest.Build(reviewtest.Spec{
		Database: "db1", Window: reviewtest.Window(30),
		Schema: &workpack.Schema{Tables: []workpack.TableFact{{
			ID: "schema/table/public.orders", Table: "public.orders",
			Columns: []workpack.ColumnFact{{Name: "id", Type: "bigint"}},
		}}},
		Indexes: &workpack.Indexes{ScansStatus: "ok", Indexes: []workpack.IndexFact{{
			ID: "index/idx/public." + name, Schema: "public", Table: "orders",
			Index: name, Scans: 0, SizeBytes: 8192, Valid: true,
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tier, err := workpack.ForModel(local, workpack.ModelOptions{
		HashIdentifiers: true, PseudonymKey: make([]byte, workpack.PseudonymKeyBytes),
	})
	if err != nil {
		t.Fatal(err)
	}
	cand := dropOf(name)
	in := Input{Pack: tier, Candidates: []candidate.Candidate{cand}}
	p, err := newPass(Settings{}, Deps{}, in)
	if err != nil {
		t.Fatal(err)
	}
	var view candidateView
	if err := json.Unmarshal([]byte(p.seed[0].Text), &view); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p.seed[0].Text, name) || strings.Contains(p.seed[0].Text, "public") {
		t.Fatal("candidate exposed a local name")
	}
	assertLinkedFact(t, p, cand.ID, view)
}

func assertLinkedFact(t *testing.T, p *pass, id string, view candidateView) {
	t.Helper()
	want := "index/idx/" + view.Target
	scope := p.known()
	if !slices.Equal(view.EvidenceIDs, []string{want}) || len(scope[id]) != 1 || !scope[id][want] {
		t.Fatal("candidate links and validation scope must name the same masked index")
	}
	for _, e := range p.seed {
		if e.ID != want {
			continue
		}
		scope["other"] = map[string]bool{}
		c := &checker{known: scope, evidence: map[string]agentloop.Evidence{"E2": e}}
		claims := []agentloop.Claim{claim(view.Target+" had 0 scans", "E2")}
		kept, _ := c.forCandidate(id, claims, "")
		wrong, _ := c.forCandidate("other", claims, "")
		if len(kept) != 1 || len(wrong) != 0 || !slices.Equal(kept[0].EvidenceIDs, []string{want}) {
			t.Fatal("citation must bind only to the candidate owning this index")
		}
		return
	}
	t.Fatal("candidate link does not resolve to a seeded model fact")
}

// Immutable renamers can be shared across candidate runs.
func TestCandidateLinksPreserveFixedSegmentsAndWholeKeys(t *testing.T) {
	r := newRenamer(map[string]string{
		"t_0000000001": "id", "t_0000000002": "work_mem", "t_0000000003": "setting",
		"t_0000000004": "public", "t_0000000005": "a",
		"t_0000000006": "My Table", "t_0000000007": `a"b`,
	})
	for _, tc := range []struct{ id, want string }{
		{"index/idx/public.id", "index/idx/t_0000000004.t_0000000001"},
		{`table/av/Public."My Table"`, "table/av/t_0000000004.t_0000000006"},
		{`stats/column/public."a""b".ID`, "stats/column/t_0000000004.t_0000000007.t_0000000001"},
		{"setting/work_mem", "setting/work_mem"},
		{"workload/family/abcdef", "workload/family/abcdef"},
		{"", ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			ev, err := candidateEvidence(candidate.Candidate{ID: "test",
				EvidenceIDs: []string{tc.id}}, r)
			if err != nil {
				t.Fatal(err)
			}
			var view candidateView
			if err := json.Unmarshal([]byte(ev.Text), &view); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(view.EvidenceIDs, []string{tc.want}) {
				t.Fatalf("evidence IDs %v, want %s", view.EvidenceIDs, tc.want)
			}
		})
	}
}
