package handoff

import (
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// Require a matching receipt even when presenting read-only links. Never derive
// a target from arbitrary SQL, rendered advice or the latest grade.
func (b Brief) matches(p *coordinator.Pilot) bool {
	c := b.Comparison
	return c != nil && c.Doubled && p != nil && p.AdvisoryOnly && p.Database == b.Database &&
		decimal(p.RunID) == b.RunID && p.QueryID == c.QueryID && decimal(p.Calls) == c.RecentCalls &&
		p.Ratio == c.Ratio && p.From.Equal(c.From) && p.To.Equal(c.To) && p.Revision != ""
}

func (b Brief) advice(v *coordinator.View) Brief {
	if b.Comparison == nil {
		return b.direct("operator", "inspect", "held", "Check the missing measurements",
			"The saved review does not establish a per-call comparison.")
	}
	if !b.Comparison.Doubled {
		return b.direct("none", "none", "held", "No action due for this comparison",
			"The query stayed below the twofold threshold. This covers only the hours shown.")
	}
	p := v.Discovery.Pilot
	if p == nil || !b.matches(p) {
		return b.direct("operator", "inspect", "held", "Inspect the slowdown",
			"There is no matching index decision. Compare the workload before proposing a fix.")
	}
	if p.PlannerRefused() {
		return b.direct("operator", "inspect", "held", "Check the planner evidence",
			"The optimizer rejected this index or its evidence conflicts. Rerun analysis.")
	}
	if p.BlockedByLock() {
		b, counts := b.contention(p)
		return b.direct("operator", "inspect", "held",
			"Inspect blockers now. Wait for locks to clear",
			counts+"Check blockers and transaction ages now. Once clear, recheck the target. "+
				"No automatic retry is confirmed.")
	}
	if p.Status != "proposed" || p.Proposal == nil {
		return b.direct("operator", "inspect", "held", "Investigate before choosing an index",
			"No supported index was matched to this query alone. Compare plans and workload mix.")
	}
	return b.index(p.Proposal).unlinked(v)
}

func (b Brief) index(a *coordinator.IndexAdvice) Brief {
	b.Target = a.Target
	for _, attr := range a.KeyAttributes {
		b.Columns = append(b.Columns, attr.Name)
	}
	return b
}

func (b Brief) unlinked(v *coordinator.View) Brief {
	for _, s := range v.Stages {
		if s.Name != "proposal" {
			continue
		}
		if s.State == "done" {
			return b.uncertain()
		}
		if s.State == "failed" || s.State == "partial" {
			return b.direct("operator", "inspect", "held", "Check the proposal receipt",
				"No current plan is confirmed. Review the failure and any conflicting plan.")
		}
	}
	if stageCode(v, "proposal") == "missing_evidence" {
		return b.stale("The grade had incomplete evidence.")
	}
	detail := "No linked plan is confirmed. Check the latest review before any submission."
	if stageCode(v, "proposal") == "disabled" {
		detail = "Plan submission is disabled. Ask an administrator to check " +
			"review.deep_review.proposals_enabled and its prerequisites. No approval exists."
	}
	return b.direct("operator", "review", "held", "Review the index advice", detail)
}

func (b Brief) uncertain() Brief {
	return b.direct("operator", "inspect", "unknown", "Reconcile the change record",
		"Inspect the scoped plan and action history before any retry or reversal.")
}

func (b Brief) withPlan(v *coordinator.View, now time.Time) Brief {
	p, l := v.Discovery.Pilot, v.Plan
	if !b.matches(p) || p.Status != "proposed" || p.Proposal == nil || p.Revision != l.Revision ||
		l.PlanHash == "" || l.PlanID <= 0 || l.ActionID != nil && *l.ActionID <= 0 ||
		l.QueueID != nil && *l.QueueID <= 0 {
		return b.uncertain()
	}
	b = b.index(p.Proposal)
	b.PlanID = decimal(l.PlanID)
	if l.QueueID != nil {
		b.QueueID = decimal(*l.QueueID)
	}
	if l.ActionID != nil {
		b.ActionID = decimal(*l.ActionID)
		return b.executed(l, now)
	}
	if l.Verdict != "" {
		return b.uncertain()
	}
	switch l.StepState {
	case "pending", "skipped":
		switch l.Status {
		case "cancelled", "rejected":
			return b.direct("none", "none", "held", "Plan closed without execution",
				"No action is due on this plan. The review remains available for reference.")
		case "voided":
			return b.stale("The proposal is no longer valid.")
		case "proposed":
			if l.Expired || !l.ExpiresAt.After(now) {
				return b.stale("The proposal expired.")
			}
			return b.timed("Review before", l.ExpiresAt).approval()
		}
	case "awaiting_approval", "awaiting_operator":
		if l.Status == "running" {
			return b.approval()
		}
		return b.uncertain()
	case "queued", "starting", "running":
	default:
		return b.uncertain()
	}
	if l.Status == "approved" || l.Status == "running" {
		return b.direct("pg_sage", "observe", "pending", "Wait for the execution receipt",
			"The plan is in progress. Do not submit a duplicate change.")
	}
	return b.uncertain()
}

func (b Brief) approval() Brief {
	return b.direct("operator", "review", "pending", "Review the proposed index",
		"Check index use, disk, write load and the maintenance window. Approval is separate.")
}
