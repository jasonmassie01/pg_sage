package policy

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/permission"
)

// AutonomyPermission is implemented by a ledger that lets a person's
// permission stand in for a level nobody has set. Recorded levels, class
// caps and safety signals bind as in Limit.
type AutonomyPermission interface {
	PermittedLimit(context.Context, ActionRequest) (AutonomyLimit, error)
}

// requestInput is what the permission decides on, with the disk space read
// for an index.
func requestInput(rt RuntimeState, req ActionRequest, now time.Time) permission.Input {
	in := permissionInput(*rt.Permission, req, now)
	if space := rt.IndexSpace; space != nil {
		in.Space = space.State
		in.AtMost1GB = space.Bytes >= 0 && space.Bytes <= 1<<30
	}
	return in
}

// actsAlone reports a change that the person lets pg_sage make by itself.
func actsAlone(rt RuntimeState, req ActionRequest, now time.Time) bool {
	return rt.Permission != nil && rt.Permission.Level == permission.ActFor &&
		req.Contract != nil && !requestIsReadOnly(req) && !req.Rollback &&
		permission.Decide(requestInput(rt, req, now)).Verdict == permission.Run
}

// autonomyLimit is the ledger's answer. Its starting level is not a decision
// anybody made, so an explicit permission takes its place.
func (gate *authorizationGate) autonomyLimit(ctx context.Context, rt RuntimeState,
	req ActionRequest) (AutonomyLimit, error) {
	if ledger, ok := gate.config.Autonomy.(AutonomyPermission); ok &&
		actsAlone(rt, req, gate.now()) {
		return ledger.PermittedLimit(ctx, req)
	}
	return gate.config.Autonomy.Limit(ctx, req)
}

// askInstead turns a silent hold of a change the person allowed into a
// question. Otherwise "Do safe things and tell me" does less than "Ask me
// first". Stops, team policy, budgets and a closed change window still hold:
// they are somebody's decision, and the window opens by itself.
func (gate *authorizationGate) askInstead(rt RuntimeState, req ActionRequest,
	d Decision) Decision {
	if d.Verdict != VerdictBlocked && d.Verdict != VerdictObserveOnly ||
		!actsAlone(rt, req, gate.now()) {
		return d
	}
	why := d.Detail
	switch d.Reason {
	case ReasonAutonomyLevel, ReasonAutonomyDowngraded:
	case ReasonTrustRampNotSatisfied:
		why = "unattended " + string(req.Contract.RiskTier) + " changes are off (" +
			tierSwitch(req.Contract.RiskTier) + ")"
	case ReasonOutsideMaintenanceWindow:
		if rt.WindowConfigured {
			return d
		}
		why = "no change window is set (trust.maintenance_window)"
	default:
		return d
	}
	asked := restricted(req, VerdictQueueApproval, ReasonApprovalRequired, why)
	asked.Trusted, asked.IndexSpace = d.Trusted, d.IndexSpace
	return asked
}

func tierSwitch(tier RiskTier) string {
	if tier == RiskSafe {
		return "trust.tier3_safe"
	}
	return "trust.tier3_moderate"
}
