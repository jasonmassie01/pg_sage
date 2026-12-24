package coordinator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/experiment"
)

// Cut the worker after its durable request or after the corresponding
// result. A replacement must never allocate a second clone. Real provider
// provisioning and cleanup have separate tests in the experiment package.
func interruptedExperiment(t *testing.T, outcome string, exhausted bool) (*Coordinator, *episode) {
	t.Helper()
	ctx := t.Context()
	c, id := fixture(t)
	c.Config.Review.DeepReview.CloneExperiments = true
	c.Experiment = &experiment.Runner{Approved: true, Database: c.Database}
	if exhausted {
		c.Config.Review.DeepReview.MaxToolCalls = 1
	}
	e, err := c.claim(ctx, id)
	if err != nil || e == nil {
		t.Fatalf("initial claim: %v", err)
	}
	if err := e.reserve(ctx, 1, 0); err != nil {
		t.Fatal(err)
	}
	if err := e.stage(ctx, time.Now(), "experiment_requested", "done", "reserved",
		strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if outcome != "" {
		if err := e.stage(ctx, time.Now(), "experiment", outcome, "recorded outcome",
			map[string]int{"receipt_id": 91}); err != nil {
			t.Fatal(err)
		}
	}
	tag, err := c.Pool.Exec(ctx, `UPDATE sage.review_investigation SET lease_until=now()
 WHERE run_id=$1 AND revision=$2`, id, e.Revision)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire first owner: %v %v", tag, err)
	}
	c.Owner = "replacement"
	return c, e
}

func TestExperimentRestartMissingResult(t *testing.T) {
	t.Run("public resume with no remaining calls", func(t *testing.T) {
		c, first := interruptedExperiment(t, "", true)
		for range 2 {
			if err := c.Resume(t.Context()); err != nil {
				t.Fatal(err)
			}
			v := readEpisode(t, c, first.RunID, "inconclusive")
			assertMissingCloneResult(t, first, v)
		}
	})
	t.Run("same candidate and second entry", func(t *testing.T) {
		c, first := interruptedExperiment(t, "", false)
		ctx := t.Context()
		next, err := c.claim(ctx, 0)
		if err != nil || next == nil || next.Revision <= first.Revision {
			t.Fatalf("replacement claim: %+v %v", next, err)
		}
		// A cancelled read cannot be interpreted as permission to retry.
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		if err := next.experiment(stopped, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("lost cancellation: %v", err)
		}
		cs := []candidate.Candidate{{ID: strings.Repeat("a", 64), Generator: "planstability",
			ActionType: "set_column_statistics"}}
		if err := next.experiment(ctx, cs); err != nil {
			t.Fatal(err)
		}
		next.Experiment = nil
		if err := next.experiment(ctx, nil); err != nil {
			t.Fatal(err)
		}
		// A late callback from the former leader must not overwrite recovery.
		err = first.stage(ctx, time.Now(), "experiment", "done", "late", nil)
		if !errors.Is(err, ErrFence) {
			t.Fatalf("late result was accepted: %v", err)
		}
		assertMissingCloneResult(t, first, readEpisode(t, c, first.RunID, "investigating"))
	})
}

func assertMissingCloneResult(t *testing.T, first *episode, v *View) {
	t.Helper()
	if v.RemainingCalls != first.Calls || v.RemainingTokens != first.Tokens || v.Plan != nil ||
		v.Revision <= first.Revision {
		t.Fatalf("replayed work or changed budgets: %+v", v)
	}
	assertStageFields(t, v, "experiment", map[string]any{
		"status": "unavailable", "request_attempt": float64(first.Revision),
		"error_class": "missing_result", "retryable": false,
	})
	for _, stage := range v.Stages {
		if stage.Name == "experiment" && (stage.State != "partial" || stage.Attempt != v.Revision ||
			!strings.Contains(stage.Reason, "cleanup") ||
			strings.Contains(string(stage.Output), "cleaned")) {
			t.Fatalf("ambiguous or misleading receipt: %+v", stage)
		}
	}
	assertSingleCloneRequest(t, first)
}

func TestExperimentRestartPreservesOutcome(t *testing.T) {
	for _, state := range []string{"done", "partial", "failed"} {
		t.Run(state, func(t *testing.T) {
			c, first := interruptedExperiment(t, state, state == "failed")
			// Neither a lost adapter nor an exhausted budget may hide a result.
			c.Experiment = nil
			if err := c.Resume(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := "waiting_observation"
			if state == "failed" {
				want = "inconclusive"
			}
			v := readEpisode(t, c, first.RunID, want)
			assertStageFields(t, v, "experiment", map[string]any{"receipt_id": float64(91)})
			for _, s := range v.Stages {
				if s.Name == "experiment" && (s.State != state || s.Attempt != first.Revision ||
					s.Reason != "recorded outcome") {
					t.Fatalf("existing outcome hidden: %+v", s)
				}
			}
			assertSingleCloneRequest(t, first)
		})
	}
}

func assertSingleCloneRequest(t *testing.T, e *episode) {
	t.Helper()
	var requests, results int
	err := e.Pool.QueryRow(t.Context(), `SELECT
 count(*) FILTER (WHERE stage='experiment_requested'),
 count(*) FILTER (WHERE stage='experiment')
 FROM sage.review_stage_run WHERE run_id=$1`, e.RunID).Scan(&requests, &results)
	if err != nil || requests != 1 || results != 1 {
		t.Fatalf("expected one request and result, got %d and %d: %v", requests, results, err)
	}
}
