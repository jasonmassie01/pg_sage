package modelpass

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// A candidate ID is an unkeyed SHA-256 of its generator, kind, target and
// SQL: a provider that sees it can confirm a guessed application, role or
// table name offline. The provider names a candidate only by its
// review-local alias, and every answer maps back to the local ID.
// No concurrency test: a pass's seed and tokens are built once and read only.

// noCandidateIDs fails when a message holds any candidate ID or a 16-hex
// prefix of one.
func noCandidateIDs(t *testing.T, in Input, calls []call) {
	t.Helper()
	for _, call := range calls {
		for _, msg := range call.msgs {
			for _, c := range in.Candidates {
				if strings.Contains(msg.Content, c.ID[:16]) {
					t.Errorf("candidate ID %s… reached the provider in a %s message",
						c.ID[:16], msg.Role)
				}
			}
		}
	}
}

func TestPrivateSubjects_NoUnkeyedCandidateIDs(t *testing.T) {
	for _, hashed := range []bool{false, true} {
		in := connectionReview(t, hashed)
		a, r := in.Candidates[0], in.Candidates[1]
		m := &scripted{reply: func(n int, _ []llm.Message) (llm.ToolResult, error) {
			switch n {
			case 0:
				return llm.ToolResult{ToolCalls: []llm.ToolCall{{Name: "read_candidate", ID: "read",
					Arguments: json.RawMessage(`{"id":"E2"}`)}}}, nil
			case 1:
				return native(answer{Ranking: []rankItem{{CandidateID: "E1",
					Rank: 1, Decision: report.DecisionKeep,
					Claims: []agentloop.Claim{claim("Review the pool size", "E1")}}}}), nil
			default:
				res := native(refutations{Refutations: []refutation{}})
				res.ToolCalls[0].Name = refuteName
				return res, nil
			}
		}}
		rep, err := Review(t.Context(), settings(3, "refute"), deps(m, &memStore{}), in)
		if err != nil || rep.ModelPass != report.PassDone || len(rep.Ranked) != 1 ||
			rep.Ranked[0].CandidateID != a.ID || len(rep.Dropped) != 1 ||
			rep.Dropped[0].CandidateID != r.ID {
			t.Fatalf("hashed=%v: aliases did not map back to local IDs: %+v (%v)", hashed,
				rep, err)
		}
		read := false
		for _, msg := range m.calls[1].msgs {
			read = read || msg.Role == "tool" && msg.ToolCallID == "read" &&
				strings.Contains(msg.Content, `"candidate_id":"E2"`)
		}
		if !read {
			t.Errorf("hashed=%v: read_candidate by alias was not answered", hashed)
		}
		noCandidateIDs(t, in, m.calls)
		seed, _, err := buildSeed(in)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range seed {
			for _, c := range in.Candidates {
				if strings.Contains(e.Text+e.Label, c.ID[:16]) {
					t.Errorf("hashed=%v: seed %s shows candidate ID %s…", hashed, e.ID, c.ID[:16])
				}
			}
		}
	}
}

// The refute task lists only aliases, so a refutation names its candidate
// by alias; it must drop the candidate it names.
func TestReview_RefuteByCandidateAliasDrops(t *testing.T) {
	in := input(t, "db1")
	factB := aliasOf(t, in, "index/idx/public.t_b")
	aliasB := aliasOf(t, in, candidatePrefix+dropOf("t_b").ID)
	m := &scripted{reply: func(n int, _ []llm.Message) (llm.ToolResult, error) {
		if n == 0 {
			return native(keepRanked(t, in, "t_a", "t_b")), nil
		}
		r := refutations{Refutations: []refutation{{CandidateID: aliasB,
			Argument: "it is read by a report",
			Claims:   []agentloop.Claim{claim("public.t_b is 16384 bytes", factB)}}}}
		res := native(r)
		res.ToolCalls[0].Name = refuteName
		return res, nil
	}}
	rep, err := Review(context.Background(), settings(3, "refute"), deps(m, nil), in)
	if err != nil || ids(rep.Ranked) != "t_a" || len(rep.Rejected) != 0 {
		t.Fatalf("ranked %s, rejected %+v (%v), want t_b refuted by alias %s",
			ids(rep.Ranked), rep.Rejected, err, aliasB)
	}
	refuted := false
	for _, d := range rep.Dropped {
		refuted = refuted || d.CandidateID == dropOf("t_b").ID &&
			strings.Contains(d.Reason, "refuted")
	}
	if !refuted {
		t.Fatalf("dropped = %+v, want t_b refuted", rep.Dropped)
	}
	noCandidateIDs(t, in, m.calls)
}
