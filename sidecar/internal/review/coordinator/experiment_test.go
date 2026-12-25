package coordinator

import (
	"context"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/experiment"
)

// Two-server integration and concurrent claims are covered by experiment.
func TestExperimentRequiresExplicitConsentAndOneDebit(t *testing.T) {
	for _, mode := range []string{"off", "no_provider", "no_candidate", "enabled", "exhausted"} {
		t.Run(mode, func(t *testing.T) {
			ep := measuredEpisode(t)
			ctx := context.Background()
			ep.Config.Review.DeepReview.CloneExperiments = mode != "off"
			if mode != "no_provider" {
				ep.Experiment = &experiment.Runner{Approved: true, Database: ep.Database}
			}
			cs := []candidate.Candidate{{Generator: "planstability", ActionType: "set_column_statistics"}}
			if mode == "no_candidate" {
				cs = nil
			}
			if mode == "exhausted" {
				ep.Calls = 0
			}
			calls := ep.Calls
			err := ep.experiment(ctx, cs)
			if mode == "exhausted" {
				if !errors.Is(err, ErrBudget) {
					t.Fatalf("no budget: %v", err)
				}
				return
			}
			want := "skipped"
			if mode == "enabled" {
				calls--
				want = "partial"
			}
			if err != nil || ep.Calls != calls {
				t.Fatalf("remaining calls %d: %v", ep.Calls, err)
			}
			var state, why string
			err = ep.Pool.QueryRow(ctx, `SELECT state,reason FROM sage.review_stage_run
   WHERE run_id=$1 AND stage='experiment'`, ep.RunID).Scan(&state, &why)
			if err != nil || state != want || why == "" {
				t.Fatalf("receipt %q %q %v", state, why, err)
			}
		})
	}
}
