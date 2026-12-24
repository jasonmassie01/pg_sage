package handoff

import (
	"github.com/pg-sage/sidecar/internal/review/followup"
)

// Highlight a conflicting 30-minute comparison for an otherwise closed watch.
// Preserve both the verdict and its scope. This is a diagnostic, never rollback
// authority. Only call out a different query when its mean at least doubled
// and the added work averaged at least one second per minute at later volume.
func (b Brief) WithFollowup(r *followup.Report) Brief {
	if r == nil || r.Problem != "" || b.Comparison == nil || b.ActionID == "" ||
		b.ActionID != r.ActionID || b.Comparison.QueryID != r.QueryID ||
		b.Task != "none" || b.Change != "settled" || r.Recovery != nil {
		return b
	}
	w := r.Observation
	if w == nil || w.State != "measured" && w.State != "partial" {
		return b
	}
	if s := w.Target; s != nil && s.BeforeMS > 0 && s.AfterMS >= 2*s.BeforeMS {
		return b.direct("operator", "inspect", "settled", "Compare the target across windows",
			b.Detail+" Its first 30-minute mean at least doubled. Check sample timing and mix.")
	}
	if w.Peers == nil || w.Peers.Slowest == nil {
		return b
	}
	p := w.Peers.Slowest
	if p.TimeChangeMS >= 30000 && p.BeforeMS > 0 && p.AfterMS >= 2*p.BeforeMS &&
		p.QueryID != "" && p.QueryID != r.QueryID {
		return b.direct("operator", "inspect", "settled", "Check a slower peer query",
			b.Detail+" Query "+p.QueryID+" at least doubled. Check its workload and plan.")
	}
	return b
}
