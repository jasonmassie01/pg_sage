package backtest

import (
	"context"
	"maps"
	"slices"
	"time"
)

// Bind only the offline trial seam. No code in these files is linked
// into the published generator, backtest runner or live verifier.
func init() {
	planTrial = weeklyAdapter
}

func weeklyAdapter(ctx context.Context, h History, p Placebo, cycle time.Duration) (
	trialPlan, error) {
	f, err := forecastWeekly(ctx, h, p, cycle)
	if err != nil {
		return trialPlan{}, err
	}
	return trialPlan{
		Start: f.start, End: f.end, Previous: slices.Clone(f.previous),
		Targets: slices.Clone(f.step.Targets), Controls: slices.Clone(f.step.Controls),
		Weights: maps.Clone(f.weights), Observe: f.observe,
	}, nil
}
