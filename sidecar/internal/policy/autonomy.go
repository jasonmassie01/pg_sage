package policy

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Earned-autonomy reasons (Sage SRE M7, AI-SRE-SPEC §7.3).
const (
	// ReasonAutonomyLevel withholds a self-initiated family action below L2:
	// pg_sage shows the proposal as a manual script.
	ReasonAutonomyLevel Reason = "autonomy_level"
	// ReasonAutonomyHandoff hands the action to a human as a one-click
	// approval (L2, or L3 when an L3 condition does not hold).
	ReasonAutonomyHandoff Reason = "autonomy_handoff"
	// ReasonAutonomyL3 executes a reversible, single-object action inside
	// the maintenance window; a human is notified.
	ReasonAutonomyL3 Reason = "autonomy_l3"
	// ReasonAutonomyDowngraded withholds the action while a downgrade
	// signal holds (error budget, failover, stale evidence, concurrency).
	ReasonAutonomyDowngraded Reason = "autonomy_downgraded"
	// ReasonAutonomyUnavailable fails closed when the ledger cannot answer.
	ReasonAutonomyUnavailable Reason = "autonomy_unavailable"
)

// AutonomyLimit is the ledger's answer for one request.
type AutonomyLimit struct {
	// Level is the effective level (0..3) the ledger allows now.
	Level int
	// Granted is the human-approved level of the family x class pair.
	Granted int
	// Downgraded reports an active downgrade signal; Reasons names them
	// and any cap that is not one (a PostgreSQL major change, earned-07).
	Downgraded bool
	Reasons    []string
	// Class is the action class the ledger resolved.
	Class string
	// Family is the ledger family the request was judged under: its
	// incident family, or the trust family of a self-initiated class.
	Family string
}

// AutonomyLimiter answers the earned-autonomy level for a request.
type AutonomyLimiter interface {
	Limit(context.Context, ActionRequest) (AutonomyLimit, error)
}

// AutonomyScope is implemented by a limiter that governs more than the
// incident families (roadmap 1.2, one trust system): every
// self-initiated request it names. For such a request the trust ramp
// never decides at authorization time; the ledger level does.
type AutonomyScope interface {
	Governs(ActionRequest) bool
}

// AutonomyDeadlineRecorder is implemented by a limiter that records the
// mandatory deadline overrides it did not restrict. Recording never
// blocks the action; a failure is the recorder's to report.
type AutonomyDeadlineRecorder interface {
	RecordDeadlineOverride(context.Context, ActionRequest, Decision)
}

const (
	autonomyHandoffLevel = 2
	autonomyExecuteLevel = 3
	// rollbackMitigationOnlyClass is the M5 mitigation-only class (an
	// approved backend cancel): it can be handed off, never auto-executed.
	rollbackMitigationOnlyClass RollbackClass = "mitigation_only"
)

// governedByAutonomy reports whether the ledger restricts req: a
// self-initiated mutation that remediates an incident family or, with a
// scoped limiter, any self-initiated class it governs. Operator
// approvals, rollbacks of pg_sage's own changes and owner-declared
// actions are never pg_sage's own initiative.
func (gate *authorizationGate) governedByAutonomy(req ActionRequest) bool {
	if gate.config.Autonomy == nil || req.OperatorApproved || req.Rollback ||
		req.Contract == nil || req.Contract.RiskTier == RiskReadOnly {
		return false
	}
	if strings.TrimSpace(req.IncidentFamily) != "" {
		return true
	}
	scope, ok := gate.config.Autonomy.(AutonomyScope)
	return ok && !req.OwnerDeclared && scope.Governs(req)
}

// selfGoverned reports a governed request without an incident family: a
// self-initiated class whose level the ledger alone decides.
func (gate *authorizationGate) selfGoverned(req ActionRequest) bool {
	return strings.TrimSpace(req.IncidentFamily) == "" && gate.governedByAutonomy(req)
}

// restrictAutonomy applies the ledger to an execute or approval verdict.
// It can only restrict: blocked, parked and observe-only verdicts pass
// through, and no level turns a non-execute verdict into execute.
func (gate *authorizationGate) restrictAutonomy(
	ctx context.Context, doc Document, runtime RuntimeState, req ActionRequest,
	base Decision,
) Decision {
	if !gate.governedByAutonomy(req) ||
		(base.Verdict != VerdictExecute && base.Verdict != VerdictQueueApproval) {
		return base
	}
	if mandatoryDeadline(doc, req, gate.now()) {
		return gate.passMandatoryDeadline(ctx, req, base)
	}
	limit, err := gate.autonomyLimit(ctx, runtime, req)
	if err != nil {
		return decisionForRequest(req, blocked(ReasonAutonomyUnavailable, err.Error()))
	}
	level := effectiveAutonomyLevel(limit, req.Contract.RollbackClass)
	note := autonomyNote(level, limit, base)
	trusted := gate.trustedVerdict(doc, runtime, req, base, limit, level)
	switch {
	case level < autonomyHandoffLevel && limit.Downgraded:
		return withTrusted(restricted(req, VerdictObserveOnly, ReasonAutonomyDowngraded,
			note), trusted)
	case level < autonomyHandoffLevel:
		return withTrusted(restricted(req, VerdictObserveOnly, ReasonAutonomyLevel, note),
			trusted)
	case level == autonomyHandoffLevel || base.Verdict == VerdictQueueApproval:
		return withTrusted(restricted(req, VerdictQueueApproval, ReasonAutonomyHandoff, note),
			trusted)
	}
	if why := l3Blocker(doc, runtime, req, gate.now(), gate.selfGoverned(req)); why != "" {
		return restricted(req, VerdictQueueApproval, ReasonAutonomyHandoff, why+"; "+note)
	}
	base.Reason, base.OffWindowOK = ReasonAutonomyL3, false
	base.Detail = note
	return base
}

// mandatoryDeadline reports a critical deadline (XID or disk) the
// standing policy lets override: waiting risks an outage, so the ledger
// level and its downgrade signals do not apply (coordinator decision
// 2026-10-02). The e-stop and the rest of the gate already decided base.
func mandatoryDeadline(doc Document, req ActionRequest, now time.Time) bool {
	return req.Deadline != nil && req.Deadline.Urgency == UrgencyCritical &&
		validDeadlineOverride(doc, req.Deadline, now)
}

// passMandatoryDeadline keeps the gate's verdict and has the ledger
// record an execution.
func (gate *authorizationGate) passMandatoryDeadline(
	ctx context.Context, req ActionRequest, base Decision,
) Decision {
	if base.Verdict != VerdictExecute {
		return base
	}
	if recorder, ok := gate.config.Autonomy.(AutonomyDeadlineRecorder); ok {
		recorder.RecordDeadlineOverride(ctx, req, base)
	}
	return base
}

// effectiveAutonomyLevel clamps the ledger's level to L0..L3 (L4 is
// reserved), to L1 while downgraded, and to the contract's own
// reversibility, so a wrong ledger answer cannot exceed the contract.
func effectiveAutonomyLevel(limit AutonomyLimit, rollback RollbackClass) int {
	level := min(max(limit.Level, 0), autonomyExecuteLevel)
	if limit.Downgraded {
		level = min(level, 1)
	}
	return min(level, reversibilityCap(rollback))
}

// reversibilityCap is the highest level a rollback class allows:
// irreversible and unknown classes never exceed L1.
func reversibilityCap(class RollbackClass) int {
	switch class {
	case RollbackReversible, RollbackNoRollbackNeeded:
		return autonomyExecuteLevel
	case rollbackMitigationOnlyClass:
		return autonomyHandoffLevel
	}
	return 1
}

// l3Blocker names the L3 condition a request misses: exactly one target
// object, and both the standing-policy window and any configured window
// open. A deadline override does not stand in for the window at L3. A
// self-initiated class keeps its tier's window rule, which the gate has
// already applied (SAFE classes never needed a window).
func l3Blocker(doc Document, runtime RuntimeState, req ActionRequest, now time.Time,
	self bool) string {
	if len(req.TargetObjs) != 1 {
		return "unbounded: L3 acts on exactly one object"
	}
	if self {
		return ""
	}
	if !inAnyWindow(doc.MaintenanceWindows, now) ||
		(runtime.WindowConfigured && !runtime.InConfiguredWindow) {
		return "outside_window: L3 acts only inside the maintenance window"
	}
	return ""
}

func autonomyNote(level int, limit AutonomyLimit, base Decision) string {
	pair := "class " + limit.Class
	if limit.Family != "" {
		pair = limit.Family + "/" + limit.Class
	}
	note := fmt.Sprintf("autonomy L%d (granted L%d, %s); restricted %s",
		level, limit.Granted, pair, base.Reason)
	if base.Detail != "" {
		note += " (" + base.Detail + ")"
	}
	switch {
	case limit.Downgraded:
		note += "; downgraded: " + strings.Join(limit.Reasons, ",")
	case len(limit.Reasons) > 0:
		// A cap that is not a downgrade signal (a PostgreSQL major change).
		note += "; capped: " + strings.Join(limit.Reasons, ",")
	}
	return note
}

func restricted(req ActionRequest, verdict Verdict, reason Reason, detail string) Decision {
	decision := decisionForRequest(req, blockedAs(verdict, reason))
	decision.Detail = detail
	return decision
}
