package coordinator

import (
	"context"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/review/candidate"
)

// Recover before any other stage can stop the resumed episode, including
// when an earlier model reservation has already spent the remaining budget.
func (e *episode) recoverExperiment(ctx context.Context) error {
	_, err := e.priorExperiment(ctx)
	return err
}

// An accepted request may have allocated a clone. Only the provider's
// receipts can establish cleanup. Leave a prior result visible even when
// this worker has no adapter or no longer finds the same candidate.
func (e *episode) priorExperiment(ctx context.Context) (bool, error) {
	var requested *int64
	var recorded bool
	err := e.Pool.QueryRow(ctx, `/* pg_sage */ SELECT
 max(attempt) FILTER (WHERE stage='experiment_requested'),
 count(*) FILTER (WHERE stage='experiment' AND (state<>'skipped' OR attempt=$2))>0
 FROM sage.review_stage_run WHERE run_id=$1 AND stage IN ('experiment_requested','experiment')`,
		e.RunID, e.Revision).Scan(&requested, &recorded)
	if err != nil {
		return false, fmt.Errorf("read previous clone experiment receipts: %w", err)
	}
	if recorded || requested == nil {
		return recorded, nil
	}
	if *requested >= e.Revision {
		// The current attempt can still be awaiting its provider result.
		return true, nil
	}
	return true, e.stage(ctx, time.Now(), "experiment", "partial",
		"Prior clone result unavailable. Check cleanup receipts before any new experiment.",
		map[string]any{"status": "unavailable", "error_class": "missing_result",
			"request_attempt": *requested, "retryable": false})
}

func (e *episode) experiment(ctx context.Context, all []candidate.Candidate) error {
	if handled, err := e.priorExperiment(ctx); err != nil || handled {
		return err
	}
	start := time.Now()
	skip := func(why string) error {
		return e.stage(ctx, start, "experiment", "skipped", why, nil)
	}
	if !e.Config.Review.DeepReview.CloneExperiments {
		return skip("clone experiments disabled")
	}
	if e.Experiment == nil {
		if e.ExperimentReason != "" {
			return skip(e.ExperimentReason)
		}
		return skip("no approved clone adapter")
	}
	for _, c := range all {
		if c.Generator != "planstability" || c.ActionType != "set_column_statistics" {
			continue
		}
		if err := e.reserve(ctx, 1, 0); err != nil {
			return err
		}
		if err := e.stage(ctx, start, "experiment_requested", "done",
			"one bounded clone experiment reserved", c.ID); err != nil {
			return err
		}
		res := e.Experiment.Candidate(ctx, c)
		state := "partial"
		if res.Cleaned && res.Proposal != nil {
			state = "done"
		}
		why := res.Reason
		if why == "" {
			why = res.Status
		}
		return e.stage(ctx, start, "experiment", state, why, res)
	}
	return skip("no column statistics candidate")
}
