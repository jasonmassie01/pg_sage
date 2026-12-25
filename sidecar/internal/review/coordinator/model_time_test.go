package coordinator

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// A zero parallel setting runs all majority samples together. Refutation is
// always rank then refute, even if the configured majority would run together.
func TestSampleWindowReservesReceiptTime(t *testing.T) {
	const second = time.Second
	for _, tc := range []struct {
		name                  string
		runs, parallel        int
		refute                bool
		parent, total, perRun time.Duration
	}{
		{"serial", 3, 1, false, 0, 295 * second, 295 * second / 3},
		{"five", 5, 1, false, 0, 295 * second, 59 * second},
		{"single", 1, 1, false, 0, 295 * second, 295 * second},
		{"parallel", 3, 0, false, 0, 295 * second, 295 * second},
		{"partial", 5, 2, false, 0, 295 * second, 295 * second / 3},
		{"refute", 5, 0, true, 0, 295 * second, 295 * second / 2},
		{"short", 3, 1, false, 3 * second, 2400 * time.Millisecond, 800 * time.Millisecond},
		{"prior work", 3, 1, false, 80 * second, 75 * second, 25 * second},
		{"long parent", 3, 1, false, 600 * second, 295 * second, 295 * second / 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ep := &episode{Coordinator: &Coordinator{Config: config.DefaultConfig()}}
				if tc.refute {
					ep.Config.Review.Consensus = config.ReviewConsensusRefute
				}
				ctx := t.Context()
				if tc.parent > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.parent)
					defer cancel()
				}
				deadline, wall := ep.sampleWindow(ctx, tc.runs, tc.parallel)
				if time.Until(deadline) != tc.total || wall != tc.perRun {
					t.Fatalf("total=%v run=%v, want %v %v", time.Until(deadline), wall,
						tc.total, tc.perRun)
				}
			})
		})
	}
}

func TestSampleBudgetDoesNotReserveAfterCancellation(t *testing.T) {
	ep := &episode{Coordinator: &Coordinator{Config: config.DefaultConfig()}, Tokens: 9999, Calls: 13}
	for _, timeout := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(t.Context(), -1)
		want := context.DeadlineExceeded
		if !timeout {
			cancel()
			ctx, cancel = context.WithCancel(t.Context())
			want = context.Canceled
		}
		cancel()
		d := modelpass.Deps{Parallel: 1}
		err := ep.reserveModel(ctx, 3, &d)
		if !errors.Is(err, want) || !d.SampleDeadline.IsZero() ||
			d.Budget.MaxSteps != 0 || ep.Tokens != 9999 || ep.Calls != 13 {
			t.Fatalf("reserve after cancellation: %v %+v", err, d.Budget)
		}
	}
}

// Record the deadline that really reaches the provider, then return a timeout
// without tying a live database fixture to a real clock delay.
type timedOutProvider struct {
	calls     atomic.Int32
	overLimit atomic.Bool
}

func (p *timedOutProvider) ChatWithTools(ctx context.Context, _ []llm.Message,
	_ []llm.ToolSpec, _ llm.ToolOptions) (llm.ToolResult, error) {
	p.calls.Add(1)
	until, ok := ctx.Deadline()
	if !ok || time.Until(until) > 295*time.Second/3 || ctx.Err() != nil {
		p.overLimit.Store(true)
	}
	return llm.ToolResult{}, context.DeadlineExceeded
}

func TestSerialTimeoutPersistsFallbackAndThreeReceipts(t *testing.T) {
	c, id := fixture(t)
	c.Platform, c.Version = "postgres", "17"
	c.Config.Review.ModelRuns = 3
	m := &timedOutProvider{}
	store := modelpass.NewStore(c.Pool)
	c.Model = modelpass.Deps{Model: m, ModelName: "controlled", Parallel: 1, Store: store}
	if err := c.Run(t.Context(), rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	v, err := Latest(t.Context(), c.Pool, c.Database)
	if err != nil || v == nil || v.State != "waiting_observation" || len(v.Report) <= 2 ||
		m.overLimit.Load() || m.calls.Load() != 3 {
		t.Fatalf("state=%+v err=%v over limit=%v calls=%d", v, err, m.overLimit.Load(), m.calls.Load())
	}
	runs, err := store.ListRuns(t.Context(), id)
	if err != nil || len(runs) != 3 {
		t.Fatalf("stored %d runs, want 3: %v", len(runs), err)
	}
	for _, r := range runs {
		if r.Status != modelpass.StatusFailed || r.ErrorClass != "timeout" {
			t.Fatalf("receipt %d: %s %s", r.Attempt, r.Status, r.ErrorClass)
		}
	}
	for _, stage := range v.Stages {
		if stage.Name == "model" && stage.State == "failed" {
			return
		}
	}
	t.Fatal("missing failed model stage beside deterministic fallback")
}
