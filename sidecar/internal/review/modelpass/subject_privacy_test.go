package modelpass

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/gen/connections"
	"github.com/pg-sage/sidecar/internal/review/report"
	"github.com/pg-sage/sidecar/internal/review/reviewtest"
)

// Synthetic sentinels include delimiters, control characters and a public schema
// prefix. Build real connection advice before deriving either sealed model tier.
const (
	privateApp   = "public:PrivateAppSentinel\"\nß"
	privateRole  = "PrivateRoleSentinel/\tκ"
	privateCloud = "projects/PrivateCloudSentinel/instances/node"
)

func connectionReview(t *testing.T, hashed bool) Input {
	t.Helper()
	at := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	local, err := reviewtest.Build(reviewtest.Spec{Database: "db1", Window: reviewtest.Window(90),
		Connections: &workpack.Connections{Hours: []workpack.ConnectionHour{{
			ID: "connections/hour/132", Hour: 132, States: "unknown", Ages: "unknown",
		}}},
		Schema: &workpack.Schema{Tables: []workpack.TableFact{{
			ID: "schema/table/public.orders", Table: "public.orders",
			Columns: []workpack.ColumnFact{{Name: "key", Type: "integer"}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cs, _, err := connections.Build(local, connections.Inputs{
		Mix: []connections.AppState{
			{Application: privateApp, State: "idle", Mean: 20, Peak: 23, PeakAt: at},
		},
		IdleInTx: []connections.IdleInTx{{Role: privateRole, AgeSeconds: 900, At: at}},
	}, candidate.Env{Database: "db1", WindowDays: 90})
	if err != nil || len(cs) != 2 || cs[0].Target != "application:"+privateApp ||
		cs[1].Target != "role:"+privateRole {
		t.Fatalf("expected local application and role advice, got %d: %v", len(cs), err)
	}
	m, err := workpack.ForModel(local, workpack.ModelOptions{
		HashIdentifiers: hashed, PseudonymKey: make([]byte, workpack.PseudonymKeyBytes),
	})
	if err != nil {
		t.Fatal(err)
	}
	return Input{RunID: 19, Database: "db1", Pack: m, Candidates: cs, Grade: testGrade()}
}

func noSubjects(t *testing.T, where string, data any) {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"PrivateAppSentinel", "PrivateRoleSentinel", "PrivateCloudSentinel",
		"PrivateSequenceSentinel", "PrivateColumnSentinel", "PrivateFallbackSentinel"} {
		if strings.Contains(string(raw), s) {
			t.Errorf("private subject %s reached %s", s, where)
		}
	}
}

func withTarget(base candidate.Candidate, gen, kind, target string) candidate.Candidate {
	base.Generator, base.Kind, base.Target = gen, kind, target
	base.ID = candidate.NewID(gen, kind, target, base.IDBody())
	return base
}

func privateViews(t *testing.T, in Input) map[string]string {
	t.Helper()
	seed, views, err := buildSeed(in)
	if err != nil {
		t.Fatal(err)
	}
	noSubjects(t, "seed labels, text or values", seed)
	aliases := map[string]string{}
	for i, c := range in.Candidates {
		var v candidateView
		alias := fmt.Sprintf("E%d", i+1)
		if err := json.Unmarshal([]byte(views[alias]), &v); err != nil {
			t.Fatal(err)
		}
		if v.ID != alias || v.Target == "" || v.Target == c.Target ||
			seed[i].Text != views[alias] ||
			!strings.Contains(seed[i].Label, v.Target) || !slices.Contains(seed[i].Values, v.Target) ||
			v.Prediction.Metric != c.Prediction.Metric {
			t.Errorf("candidate %d has inconsistent or unmasked target", i)
		}
		result, err := tools(in.Pack, views)[1].Run(t.Context(),
			json.RawMessage(`{"id":"`+alias+`"}`))
		if err != nil || result.Text != views[alias] || result.Status != "ok" {
			t.Fatalf("candidate %d mismatched tool output: %v", i, err)
		}
		noSubjects(t, "candidate tool", result)
		if prior, ok := aliases[c.Target]; ok && prior != v.Target {
			t.Error("one subject got multiple aliases")
		}
		for name, alias := range aliases {
			if name != c.Target && alias == v.Target {
				t.Error("merged distinct subjects")
			}
		}
		aliases[c.Target] = v.Target
	}
	return aliases
}

func TestPrivateSubjects_StableAcrossOrderAndPackSettings(t *testing.T) {
	var previous map[string]string
	for _, hashed := range []bool{false, true} {
		in := connectionReview(t, hashed)
		a, r := in.Candidates[0], in.Candidates[1]
		in.Candidates = append(in.Candidates,
			withTarget(a, "connections", "recycle_herd", a.Target),
			withTarget(r, "connections", "role_connection_limit", r.Target),
			withTarget(a, "connections", "pooler_sizing", "application:"),
			withTarget(r, "connections", "idle_in_transaction_timeout", "role:"+privateApp),
			withTarget(r, "connections", "new_kind", "opaque:PrivateFallbackSentinel"),
			withTarget(a, "capacity", "right_size", "instance:"+privateCloud))
		aliases := privateViews(t, in)
		slices.Reverse(in.Candidates)
		again := privateViews(t, in)
		for subject, alias := range aliases {
			if again[subject] != alias || (previous != nil && previous[subject] != alias) {
				t.Error("alias depended on input order or catalog hashing")
			}
		}
		previous = aliases
	}
}

func TestPrivateSubjects_HashedCatalogFallback(t *testing.T) {
	in := connectionReview(t, true)
	c := withTarget(in.Candidates[0], "schemadebt", "int4_key",
		"public.orders.PrivateColumnSentinel")
	c.Prediction.Source = "sage.runway_samples sequence PrivateSequenceSentinel epoch test"
	c.EvidenceIDs = []string{"schema/table/public.orders", "stats/column/" + c.Target}
	in.Candidates = []candidate.Candidate{c}
	privateViews(t, in)
	if !strings.Contains(in.Candidates[0].Prediction.Source, "PrivateSequenceSentinel") ||
		len(in.Candidates[0].EvidenceIDs) != 2 {
		t.Fatal("local prediction or evidence was rewritten")
	}
}

func TestPrivateSubjects_RankToolAndRefutation(t *testing.T) {
	for _, hashed := range []bool{false, true} {
		in := connectionReview(t, hashed)
		a, r := in.Candidates[0], in.Candidates[1]
		m := &scripted{reply: func(n int, _ []llm.Message) (llm.ToolResult, error) {
			switch n {
			case 0:
				return llm.ToolResult{ToolCalls: []llm.ToolCall{{Name: "read_candidate", ID: "read",
					Arguments: json.RawMessage(`{"id":"E2"}`)}}}, nil
			case 1:
				return native(answer{Ranking: []rankItem{{CandidateID: a.ID,
					Rank: 1, Decision: report.DecisionKeep,
					Claims: []agentloop.Claim{claim("Review the pool size", "E1")}}}}), nil
			default:
				res := native(refutations{Refutations: []refutation{}})
				res.ToolCalls[0].Name = refuteName
				return res, nil
			}
		}}
		rep, err := Review(t.Context(), settings(3, "refute"), deps(m, &memStore{}), in)
		if err != nil || rep.ModelPass != report.PassDone || m.count() != 3 ||
			len(rep.Ranked) != 1 || rep.Ranked[0].Target != a.Target ||
			len(rep.Dropped) != 1 || rep.Dropped[0].Target != r.Target {
			t.Fatalf("missing local rank or drop, status %s after %d calls: %v",
				rep.ModelPass, m.count(), err)
		}
		tool := false
		for _, call := range m.calls {
			noSubjects(t, "provider messages", call.msgs)
			for _, msg := range call.msgs {
				if msg.Role == "tool" && msg.ToolCallID == "read" &&
					strings.Contains(msg.Content, `"candidate_id":"E2"`) {
					tool = true
				}
			}
		}
		if !tool {
			t.Fatal("read_candidate was never delivered to the model")
		}
	}
}

func TestPrivateSubjects_ReaderPolicy(t *testing.T) {
	if ToolPolicy != "review-readers/11" {
		t.Fatalf("wrong reader policy for private subject aliases: %s", ToolPolicy)
	}
}

// Keep the database label and GUC exactly even when a catalog identifier is a
// substring. A catalog-only name uses the pack's identity, not the subject alias.
func TestPrivateSubjects_DocumentedPublicTargets(t *testing.T) {
	in := connectionReview(t, true)
	r := newRenamer(in.Pack.Pseudonyms)
	masked := r.hide("public.orders.key")
	if strings.Contains(masked, "public") || strings.Contains(masked, "key") {
		t.Fatal("expected pseudonyms in the sealed tier")
	}
	for _, tc := range []struct{ gen, target, want string }{
		{"capacity", "database:public-db", "database:public-db"},
		{"config", "public.key", "public.key"},
		{"schemadebt", "public.orders.key", masked},
		{"capacity", "table:public.orders", "table:" + r.hide("public.orders")},
	} {
		c := withTarget(in.Candidates[0], tc.gen, "example", tc.target)
		one := in
		one.Candidates = []candidate.Candidate{c}
		_, views, err := buildSeed(one)
		if err != nil {
			t.Fatal(err)
		}
		var v candidateView
		if err := json.Unmarshal([]byte(views["E1"]), &v); err != nil || v.Target != tc.want ||
			!slices.Equal(v.EvidenceIDs, c.EvidenceIDs) {
			t.Errorf("mismatched target %s or evidence IDs for %s: %v", tc.target, tc.gen, err)
		}
	}
}

// The sealed model pack can be decoded without a reverse mapping. Fail closed
// on a target added later by a local-only catalog reader.
func TestPrivateSubjects_NoMapAfterDecode(t *testing.T) {
	in := connectionReview(t, true)
	m, err := workpack.Decode(in.Pack.Body, in.Pack.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	in.Pack = m
	in.Candidates = []candidate.Candidate{
		withTarget(in.Candidates[0], "planstability", "stats", "public.orders.PrivateColumnSentinel"),
	}
	privateViews(t, in)
}
