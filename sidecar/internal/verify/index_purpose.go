package verify

import "time"

const (
	PurposeForeignKey  = "foreign_key"
	PurposePerformance = "performance"
)

// Watches created before role-scoped measurement and other
// changes and existing untagged watches retain their recorded criterion.
func indexTargets(state WatchState, obs observations, now time.Time) []int64 {
	c := state.Criterion
	hours := now.Sub(state.ExecutedAt).Hours()
	if c.Purpose == "" || hours <= 0 || state.ExecutedAt.IsZero() {
		return c.TargetIDs
	}
	ids := make([]int64, 0, len(c.TargetIDs))
	for _, id := range c.TargetIDs {
		before, after := obs.before[id], obs.after[id]
		delta := after.AverageLatency - before.AverageLatency
		if delta > 0 && delta.Seconds()*float64(after.Samples) < 3.6*hours {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

// A valid FK serves future parent deletes even
// when no measured statement benefited. Missing evidence earns no credit.
func keepUnprovenIndex(c Criterion, v Verdict) Verdict {
	if c.Purpose == "" || v.Reason == "invalid_index" || v.Status == "extended" {
		return v
	}
	if v.Outcome == OutcomeInsufficient || v.Outcome == OutcomeUnverifiable ||
		v.Outcome == OutcomeNeutral {
		v.Revert, v.Retain, v.Status = false, true, "unverifiable"
		return v
	}
	if !v.Revert {
		return v
	}
	switch v.Reason {
	case "observation_unavailable":
		v.Outcome = OutcomeUnverifiable
	case "insufficient_samples":
		v.Outcome = OutcomeInsufficient
	case "no_gain":
		v.Outcome = OutcomeNeutral
	default:
		if c.Purpose != PurposeForeignKey {
			return v
		}
	}
	v.Revert, v.Retain = false, true
	if v.Status == "reverted" {
		v.Status = "unverifiable"
	}
	return v
}
