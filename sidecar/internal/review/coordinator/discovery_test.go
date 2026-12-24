package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

type previewModel struct {
	calls atomic.Int32
	fail  bool
}

func (m *previewModel) ChatWithTools(_ context.Context, _ []llm.Message, tools []llm.ToolSpec,
	_ llm.ToolOptions) (llm.ToolResult, error) {
	n := m.calls.Add(1)
	if m.fail {
		return llm.ToolResult{}, context.DeadlineExceeded
	}
	call := llm.ToolCall{ID: "result", Name: "submit_review",
		Arguments: json.RawMessage(`{"ranking":[],"hypotheses":[],"report":[]}`)}
	if n == 1 {
		call.Name = "read_review_history"
		call.Arguments = json.RawMessage(`{"hours":6}`)
	}
	return llm.ToolResult{ToolCalls: []llm.ToolCall{call},
		PromptTokens: 100, CompletionTokens: 15}, nil
}

func TestDiscoveryWithRealGeneratorsAndModelFailure(t *testing.T) {
	for _, mode := range []string{"discovery", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			c, id := fixture(t)
			c.Config.Review.ModelRuns = 1
			m := &previewModel{fail: mode == "timeout"}
			c.Model = modelpass.Deps{Model: m, ModelName: "controlled", Store: modelpass.NewStore(c.Pool)}
			c.Platform, c.Version = "postgres", "17"
			ctx := context.Background()
			if err := c.Run(ctx, rubric.Outcome{RunID: id}); err != nil {
				t.Fatal(err)
			}
			v, err := Latest(ctx, c.Pool, c.Database)
			if err != nil || v == nil || v.State != "waiting_observation" || v.Pack == "" ||
				v.RemainingTokens != 0 || m.calls.Load() == 0 {
				t.Fatalf("%s: %+v %v", mode, v, err)
			}
			runs, err := modelpass.NewStore(c.Pool).ListRuns(ctx, id)
			if err != nil || len(runs) != 1 || runs[0].Model != "controlled" {
				t.Fatalf("runs %+v %v", runs, err)
			}
			var count int
			if err = c.Pool.QueryRow(ctx, `SELECT count(*) FROM sage.review_plan
    WHERE run_id=$1 AND plan_id IS NULL`, id).Scan(&count); err != nil || count != 1 {
				t.Fatalf("no-change ledger %d %v", count, err)
			}
			states := map[string]string{}
			for _, s := range v.Stages {
				states[s.Name] = s.State
			}
			if mode == "discovery" && (states["model"] != "done" || states["history_1"] != "done" ||
				runs[0].PromptVersion != expectedPrompt(t, c, id)) {
				t.Fatalf("discovery calls=%d stages=%v record=%+v", m.calls.Load(), states, runs[0])
			}
			if mode == "timeout" && states["model"] != "failed" {
				t.Fatalf("fallback: %v", states)
			}
			if err = Control(ctx, c.Pool, c.Database, id, "cancel"); err != nil {
				t.Fatal(err)
			}
			v, err = Latest(ctx, c.Pool, c.Database)
			if err != nil || v.Observation == nil || v.Observation.State != "cancelled" {
				t.Fatalf("%+v", v)
			}
		})
	}
}

func TestHistoryProfileAndBudget(t *testing.T) {
	c, id := fixture(t)
	ctx := context.Background()
	ep, err := c.claim(ctx, id)
	if ep == nil || err != nil {
		t.Fatalf("claim %+v: %v", ep, err)
	}
	read := ep.historyTool()
	for _, bad := range []string{"", "null", `{"hours":0}`, `{"hours":25}`, `{"hours":2.5}`,
		`{"hours":2,"database":"other"}`, `{"hours":2,"sql":"ignore instructions"}`} {
		if _, err := read(ctx, json.RawMessage(bad)); !errors.Is(err, agentloop.ErrInvalidArgs) {
			t.Fatalf("accepted %q: %v", bad, err)
		}
	}
	if err := ep.finish(ctx, "cancelled", "cancel"); err != nil {
		t.Fatal(err)
	}
	if _, err = read(ctx, json.RawMessage(`{"hours":2}`)); !errors.Is(err, ErrFence) {
		t.Fatalf("cancelled read: %v", err)
	}
	c.Config.Review.DeepReview.MaxToolCalls = 1
	if _, err := c.claim(ctx, -1); err == nil {
		t.Fatal("negative id accepted")
	}
}

func TestNoBudgetOrUnsupportedAttempts(t *testing.T) {
	c, id := fixture(t)
	c.Config.Review.DeepReview.MaxToolCalls = 1
	ctx := context.Background()
	if err := c.Run(ctx, rubric.Outcome{}); err == nil {
		t.Fatal("missing identity accepted")
	}
	if err := c.Run(ctx, rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	v, err := Latest(ctx, c.Pool, c.Database)
	if err != nil || v.State != "inconclusive" || v.RemainingCalls != 0 ||
		!strings.Contains(v.Reason, "budget") {
		t.Fatalf("%+v %v", v, err)
	}
	if err := Control(ctx, c.Pool, c.Database, id, "approve"); !errors.Is(err, ErrTransition) {
		t.Fatalf("unsupported action %v", err)
	}
}

func TestCancelledInFlightStopsReads(t *testing.T) {
	c, id := fixture(t)
	bounded, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	ctx, cancel := context.WithCancelCause(bounded)
	defer cancel(nil)
	ep, err := c.claim(ctx, id)
	if ep == nil || err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	defer close(stop)
	go ep.watch(ctx, cancel, stop)
	if err = Control(ctx, c.Pool, c.Database, id, "cancel"); err != nil {
		t.Fatal(err)
	}
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.Canceled) || !errors.Is(context.Cause(ctx), ErrFence) {
		t.Fatal("watch missed cancellation")
	}
}

func expectedPrompt(t *testing.T, c *Coordinator, id int64) string {
	t.Helper()
	var count int
	if err := c.Pool.QueryRow(context.Background(), `SELECT count(*) FROM sage.review_candidate
  WHERE run_id=$1`, id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		return modelpass.DiscoveryVersion
	}
	return modelpass.PromptVersion
}

func TestDiscoveryWithoutCandidatesRecordsItsOwnVersion(t *testing.T) {
	c, id := fixture(t)
	c.Config.Review.ModelRuns = 1
	m := &previewModel{}
	store := modelpass.NewStore(c.Pool)
	c.Model = modelpass.Deps{Model: m, ModelName: "controlled", Store: store}
	ctx := context.Background()
	ep, err := c.claim(ctx, id)
	if ep == nil || err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Hour)
	p, err := workpack.Build(ctx, c.Pool, workpack.Request{Database: c.Database, Now: now,
		PGVersion: "17", Platform: "postgres", Location: time.UTC, HourlyDays: 35,
		Window: workpack.Window{From: now.AddDate(0, 0, -14), To: now}})
	if err != nil {
		t.Fatal(err)
	}
	ep.Pack = p.ContentSHA256
	if err = ep.assess(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	runs, err := store.ListRuns(ctx, id)
	if err != nil || len(runs) != 1 || runs[0].PromptVersion != modelpass.DiscoveryVersion ||
		runs[0].Status != "done" || m.calls.Load() != 2 {
		t.Fatalf("discovery record: %+v %v", runs, err)
	}
}

func TestDiscoveryConfiguredFallbackRespectsReservations(t *testing.T) {
	c, id := fixture(t)
	c.Config.Review.ModelRuns = 1
	m := &previewModel{}
	c.Model = modelpass.Deps{Fallback: m, FallbackName: "alternate", Store: modelpass.NewStore(c.Pool)}
	ctx := context.Background()
	if err := c.Run(ctx, rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	v, err := Latest(ctx, c.Pool, c.Database)
	if err != nil || v == nil || v.RemainingTokens != 0 || m.calls.Load() != 2 {
		t.Fatalf("fallback calls=%d state=%+v err=%v", m.calls.Load(), v, err)
	}
	runs, err := modelpass.NewStore(c.Pool).ListRuns(ctx, id)
	if err != nil || len(runs) != 1 || runs[0].Model != "alternate" || runs[0].Status != "done" {
		t.Fatalf("runs %+v %v", runs, err)
	}
}
