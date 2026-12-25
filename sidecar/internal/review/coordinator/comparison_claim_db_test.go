//go:build cgo

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/report"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

const (
	queryRise     = "Time per call increased between comparable windows."
	workloadRise  = "Database-wide mean execution time per call increased."
	workloadCheck = "Check whether workload composition shifted."
)

// Only model dispatch is scripted. Exercise both SQL readers, the real evidence
// alias mapping, filter, consensus and saved run. Each case has a fresh database.
type comparisonModel struct{}

func (comparisonModel) ChatWithTools(_ context.Context, msgs []llm.Message, _ []llm.ToolSpec,
	_ llm.ToolOptions) (llm.ToolResult, error) {
	aliases := map[string]string{}
	for _, msg := range msgs {
		if msg.Role == "tool" {
			alias, _, ok := strings.Cut(msg.Content, " ")
			if !ok || !strings.HasPrefix(alias, "E") {
				return llm.ToolResult{}, errors.New("comparison reader unavailable")
			}
			aliases[msg.ToolCallID] = alias
		}
	}
	if len(aliases) == 0 {
		const history = `{"hours":2,"sql":"SELECT hours_ago,calls,mean_ms FROM review_hourly"}`
		return llm.ToolResult{ToolCalls: []llm.ToolCall{
			{ID: "sample", Name: "read_review_signal", Arguments: []byte(`{"topic":"regression"}`)},
			{ID: "mix", Name: "read_review_history", Arguments: []byte(history)},
		}, PromptTokens: 100, CompletionTokens: 50}, nil
	}
	body, err := json.Marshal(map[string]any{
		"ranking": []string{},
		"hypotheses": []report.Hypothesis{{
			Title: "Check the workload mix", Kind: "query", Target: "recent workload",
			Claims: []agentloop.Claim{
				{Text: queryRise, EvidenceIDs: []string{aliases["sample"]}},
				{Text: workloadRise, EvidenceIDs: []string{aliases["mix"]}},
				{Text: workloadCheck, EvidenceIDs: []string{aliases["mix"]}},
			},
		}},
	})
	if err != nil {
		return llm.ToolResult{}, err
	}
	return llm.ToolResult{ToolCalls: []llm.ToolCall{
		{ID: "answer", Name: "submit_review", Arguments: body},
	}, PromptTokens: 200, CompletionTokens: 100}, nil
}

type comparisonCase struct {
	name                   string
	calls                  int
	queryFactor, mixFactor float64
	reset, query, workload bool
}

func TestComparisonClaimReaders(t *testing.T) {
	for _, tc := range []comparisonCase{
		{"complete", 10, 2.5, 0, false, true, true},
		{"sparse", 8, 2.5, 0, false, false, false},
		{"reset", 100, 2.5, 0, true, false, false},
		{"level", 100, 1, 0, false, false, false},
		{"quicker workload", 100, 2.5, 0.1, false, true, false},
		{"quicker query", 100, 0.5, 2, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, id := fixture(t)
			ctx := t.Context()
			c.Platform, c.Version = "postgres", "17"
			c.Config.Review.ModelRuns = 1
			store := modelpass.NewStore(c.Pool)
			c.Model = modelpass.Deps{Model: comparisonModel{}, ModelName: "script", Store: store}
			seedComparison(t, c, tc)
			if err := c.Run(ctx, rubric.Outcome{RunID: id}); err != nil {
				t.Fatal(err)
			}
			v, err := ByID(ctx, c.Pool, c.Database, id)
			if err != nil || v == nil || v.Plan != nil {
				t.Fatalf("read-only review: %v %v", v, err)
			}
			wantState := "concluded"
			if tc.reset || tc.calls < 10 {
				wantState = "waiting_observation"
			}
			if v.State != wantState {
				t.Fatalf("state=%s (%s), want %s", v.State, v.Reason, wantState)
			}
			runs, err := store.ListRuns(ctx, id)
			if err != nil || len(runs) != 1 || runs[0].Status != "done" {
				t.Fatalf("model records=%d, want a completed run: %v", len(runs), err)
			}
			checkComparisonClaims(t, v, runs[0], tc)
			var clean bool
			err = c.Pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM sage.plan)
 AND NOT EXISTS(SELECT FROM sage.action_queue) AND NOT EXISTS(SELECT FROM sage.action_log)`).
				Scan(&clean)
			if err != nil || !clean {
				t.Fatalf("model review had side effects: %v %v", clean, err)
			}
		})
	}
}

// Include the current hour so a UTC rollover preserves the same expected ratio.
// Extra queries differ each hour. They can change the whole workload average
// without qualifying as an adjacent comparison of the selected query.
func seedComparison(t *testing.T, c *Coordinator, tc comparisonCase) {
	t.Helper()
	_, err := c.Pool.Exec(t.Context(), `WITH dates AS (
 SELECT i,date_trunc('hour',now())-i*interval '1 hour' AS h FROM generate_series(0,2) i
 )
 INSERT INTO sage.query_rollup_hourly(queryid,hour,calls,exec_ms,rows,shared_blks_hit,
 shared_blks_read,temp_blks_read,temp_blks_written,epoch_break,pairs)
 SELECT -9223372036854775807,h,$1::bigint,100*power($2::float8,2-i),1,1,0,0,0,$3::bool,5
 FROM dates
 UNION ALL SELECT i+21,h,1000,10000*power($4::float8,2-i),1,1,0,0,0,false,5
 FROM dates WHERE $4::float8>0`, tc.calls, tc.queryFactor, tc.reset, tc.mixFactor)
	if err != nil {
		t.Fatal(err)
	}
}

func checkComparisonClaims(t *testing.T, v *View, run modelpass.RunRecord, tc comparisonCase) {
	t.Helper()
	var doc struct{ Analysis report.Report }
	if err := json.Unmarshal(v.Report, &doc); err != nil || len(doc.Analysis.Hypotheses) != 1 {
		t.Fatalf("lost safe follow-up: hypotheses=%d, err=%v", len(doc.Analysis.Hypotheses), err)
	}
	accepted := map[string]bool{}
	rejected := map[string]bool{}
	for _, claim := range doc.Analysis.Hypotheses[0].Claims {
		want := "/history_"
		if claim.Text == queryRise {
			want = "/probe_"
		}
		if len(claim.EvidenceIDs) != 1 || !strings.Contains(claim.EvidenceIDs[0], want) {
			t.Fatalf("wrong evidence source for %q", claim.Text)
		}
		accepted[claim.Text] = true
	}
	for _, d := range run.DroppedClaims {
		if d.Reason != agentloop.DropUngrounded {
			t.Fatalf("wrong drop reason: %+v", d)
		}
		rejected[d.Text] = true
	}
	if run.KeptClaims != len(accepted) || run.KeptClaims+len(run.DroppedClaims) != 3 {
		t.Fatalf("saved %d claims with %d drops", run.KeptClaims, len(run.DroppedClaims))
	}
	for text, want := range map[string]bool{
		queryRise: tc.query, workloadRise: tc.workload, workloadCheck: true,
	} {
		if accepted[text] != want || rejected[text] == want {
			t.Errorf("claim=%q kept=%v dropped=%v, want kept=%v", text, accepted[text], rejected[text], want)
		}
	}
}
