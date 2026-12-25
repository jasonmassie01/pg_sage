package policy

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/permission"
)

// A reviewed request is still bound by a permission reduction while waiting
// for a lease. Narrowing and read-only requests never need a grant to mutate.
func permissionHold(rt RuntimeState, req ActionRequest) (Decision, bool) {
	if space := rt.IndexSpace; space != nil && space.State == permission.SpaceShort {
		text, fix := permission.Words(permission.NoSpace)
		return restricted(req, VerdictBlocked, ReasonNoSpace, text+" "+fix), true
	}
	if rt.Permission == nil || requestIsReadOnly(req) {
		return Decision{}, false
	}
	if req.OperatorApproved && req.Contract != nil {
		// Passing this check does not authorize the action. Team policy,
		// privileges, window, principal and receipt checks still apply.
		in := permissionInput(*rt.Permission, req, time.Now())
		d := permission.Approve(in)
		if d.Verdict.Rank() < permission.Run.Rank() {
			return restricted(req, VerdictObserveOnly, ReasonObserveOnly, d.Text+" "+d.Fix), true
		}
	}
	level := rt.Permission.Level
	if level.Valid() && level != permission.Watch {
		return Decision{}, false
	}
	d := permission.Decide(permission.Input{Permission: level, Validated: true})
	return restricted(req, VerdictObserveOnly, ReasonObserveOnly, d.Text+" "+d.Fix), true
}

// Ask is an instruction to request review. A low earned-autonomy level
// blocks running alone, but must not suppress the review request itself.
// Existing policy, facts, agent and window controls still bind at execution.
func (gate *authorizationGate) permissionQuestion(ctx context.Context,
	rt RuntimeState, req ActionRequest) (Decision, bool) {
	if rt.Permission == nil || requestIsReadOnly(req) || req.Rollback {
		return Decision{}, false
	}
	now := gate.now()
	in := permissionInput(*rt.Permission, req, now)
	if space := rt.IndexSpace; space != nil {
		in.Space = space.State
		in.AtMost1GB = space.Bytes >= 0 && space.Bytes <= 1<<30
	}
	d := permission.Decide(in)
	if d.Verdict != permission.Ask {
		return Decision{}, false
	}
	doc, err := gate.policy(ctx, req)
	if err != nil || ValidateDocument(doc) != nil {
		return blocked(ReasonPolicyUnavailable, errorDetail(err)), true
	}
	if !containsChangeClass(doc.AllowedChangeClasses, ChangeClass(req.Feature)) {
		return gate.decision(req, VerdictBlocked, ReasonChangeClassNotAllowed), true
	}
	if !knownRisk(req.Contract.RiskTier) {
		return blocked(ReasonUnknownRiskTier, ""), true
	}
	result := restricted(req, VerdictQueueApproval, ReasonApprovalRequired, d.Text)
	return gate.awaitVerification(ctx, req, result), true
}

func permissionInput(row permission.Record, req ActionRequest, now time.Time) permission.Input {
	kind := req.Contract.ActionType
	action, _ := permission.ForChange(kind, permission.StatementFacts(kind, req.SQL))
	// Do not assume an unverified index is small or that a session is idle.
	// Only execution paths which reached SQL validation can call this.
	in := permission.Input{Purpose: permission.Change, Permission: row.Level,
		Kind: action.Kind, Hazard: action.Hazard, Validated: true, Privileged: true,
		LearningDay: row.Day(now), SteppedBack: row.RequiresReview(action.Kind)}
	if dl := req.Deadline; dl != nil && dl.Urgency == UrgencyCritical && dl.HardAt.After(now) {
		in.Critical = dl.Kind == DeadlineXID || dl.Kind == DeadlineDisk
	}
	return in
}
