package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/policy"
)

var (
	// ErrActionWithheld wraps every verdict other than execute.
	ErrActionWithheld = errors.New("action withheld by policy")
	// ErrDDLSlotUnavailable reports that every DDL slot was busy for an
	// intent that does not wait for one.
	ErrDDLSlotUnavailable = errors.New("DDL concurrency limit reached")
)

// applyGrace lets PostgreSQL's statement_timeout fire before the execution
// deadline, so a timed-out CONCURRENTLY build fails cleanly instead of
// being cancelled from the client side.
const applyGrace = time.Minute

// ActionIntent is one change routed through Apply, the single execution
// pipeline shared by the executor cycle, operator actions, custodians,
// verified indexes and retention deletes (G4-I07).
type ActionIntent struct {
	// Request is what the standing gate authorizes, before and after the
	// lease and slot waits.
	Request policy.ActionRequest
	// Authorize replaces the gate request for kinds with their own
	// authorization (operator approvals). It runs at both authorization
	// points.
	Authorize func(context.Context) (ActionPolicyDecision, error)
	// FirstDecision is the gate's authorization of Request that the caller
	// made just before Apply to route the change (the executor cycle). It is
	// Apply's first authorization, so the gate evaluates the change once
	// before the waits; the re-authorization after them still asks it.
	FirstDecision *ActionPolicyDecision
	// Lease is the finding whose change takes a typed-target lease on its
	// targets when it is a leased mutation; nil takes none.
	Lease *analyzer.Finding
	// TargetLease is an explicit typed-target lease (operator actions and
	// retention); it takes precedence over Lease.
	TargetLease *TargetLease
	// WaitForSlot blocks for a DDL slot; otherwise a busy executor skips.
	WaitForSlot bool
	// SlotHeld means the caller already holds a DDL slot for the whole
	// request: an operator action waits for it, bounded by the HTTP
	// request, before anything else.
	SlotHeld bool
	// Admit is an optional precondition checked after the authorization
	// (load admission records its verdict in that decision).
	Admit func(ctx context.Context, decisionID int64) error
	// Execute runs and records the change under the execution deadline and
	// returns the action_log id. It receives the re-authorized decision,
	// whose policy lock ceiling caps its statements (lockOption).
	Execute func(ctx context.Context, decision ActionPolicyDecision) (int64, error)
	// Verify post-checks a recorded change; nil when Execute starts its own
	// durable verification.
	Verify func(ctx context.Context, actionID int64) error
	// Refused records a failure after the authorization (a lease that could
	// not be taken for a reason other than a conflict).
	Refused func(ctx context.Context, decisionID int64, err error)
}

// WithheldError reports a verdict other than execute. Reauthorized marks a
// refusal by the re-authorization that follows the lease and slot waits.
type WithheldError struct {
	Decision     ActionPolicyDecision
	Reauthorized bool
}

func (e *WithheldError) Error() string {
	stage := "authorization"
	if e.Reauthorized {
		stage = "re-authorization"
	}
	return fmt.Sprintf("%s: %s refused %s", ErrActionWithheld, stage,
		humanPolicyReason(e.Decision))
}

func (e *WithheldError) Unwrap() error { return ErrActionWithheld }

// Apply is the one execution pipeline: authorize → DDL slot → lease →
// re-authorize → execute and record under a mandatory deadline → verify.
// The re-authorization follows every wait, so an emergency stop or policy
// change made while the action waited stops it; from the re-authorization
// on, the run is in-flight work that CancelInFlight cancels. It returns the
// action_log id; a policy refusal is a *WithheldError.
func (e *Executor) Apply(ctx context.Context, intent ActionIntent) (actionID int64, err error) {
	// The gate's execute decisions hold their budget slot until the change
	// they authorized returns; its action_log row then carries the usage.
	var held []int64
	if intent.Authorize == nil {
		defer func() { e.releaseBudget(ctx, held...) }()
	}
	stageTimeout := e.applyTimeoutFor(intentStatement(intent))
	waitCtx, cancelWait := context.WithTimeout(ctx, stageTimeout)
	defer cancelWait()
	first, err := e.authorizeIntent(waitCtx, intent, false)
	held = append(held, first.DecisionID)
	if err != nil {
		return 0, err
	}
	release, leased, err := e.prepareIntent(waitCtx, intent, first)
	if err != nil {
		return 0, err
	}
	defer release()
	runCtx, cancelRun := context.WithTimeout(ctx, stageTimeout)
	defer cancelRun()
	if ref := policy.RequestPrincipal(ctx, intent.Request); ref != nil && !policy.IsNarrowing(intent.Request) {
		runCtx = policy.WithPrincipalRef(runCtx, *ref)
	}
	runCtx, run, err := e.inflight.begin(runCtx, intent.Request.SQL,
		e.restartLabel(intent.Request))
	if err != nil {
		return 0, err
	}
	defer func() { e.inflight.end(run, actionID) }()
	// The re-authorization runs under this action's own change lease, which
	// the earned-autonomy ledger must not count as a concurrent writer.
	intent.Request.LeaseHeld = leased
	final, err := e.authorizeIntent(runCtx, intent, true)
	held = append(held, final.DecisionID)
	if err != nil {
		return 0, err
	}
	if cause := run.stopCause(); cause != nil {
		return 0, &StoppedError{Cause: cause}
	}
	return e.executeAuthorized(runCtx, intent, final)
}

// authorizeIntent asks the standing gate, the only authority. No gate
// fails closed.
func (e *Executor) authorizeIntent(
	ctx context.Context, intent ActionIntent, reauthorize bool,
) (ActionPolicyDecision, error) {
	if intent.Authorize != nil {
		return intent.Authorize(ctx)
	}
	gate := e.StandingPolicyGate()
	decision := ActionPolicyDecision{
		Decision: PolicyDecisionBlocked, RiskTier: "unknown",
		BlockedReason: reasonNoStandingPolicy,
	}
	switch {
	case !reauthorize && intent.FirstDecision != nil:
		decision = *intent.FirstDecision
	case gate != nil:
		decision = standingPolicyDecision(gate.Authorize(ctx, intent.Request))
	}
	if decision.Decision != PolicyDecisionExecute {
		return decision, &WithheldError{Decision: decision, Reauthorized: reauthorize}
	}
	return e.checkAnswer(ctx, intent, decision)
}

// prepareIntent runs the admission checks (the intent's own, then the
// maintenance-privilege precheck of a VACUUM or autovacuum ALTER TABLE),
// takes a DDL slot, checks the free connections and takes the typed-target
// lease (parking, refusing or queueing on a conflict per serialize_mode),
// and returns their release and whether a lease is held.
func (e *Executor) prepareIntent(
	ctx context.Context, intent ActionIntent, first ActionPolicyDecision,
) (func(), bool, error) {
	admit, stop := e.approvalStage(ctx, first)
	defer stop()
	if intent.Admit != nil {
		if err := intent.Admit(admit, first.DecisionID); err != nil {
			return nil, false, err
		}
	}
	if report := e.ReviewAccess(admit, intentStatement(intent)); report != nil {
		return nil, false, e.withholdMaintenance(admit, first, report.Code, report.Reason, nil)
	}
	if err := e.admitMaintenance(admit, intentStatement(intent), first); err != nil {
		return nil, false, err
	}
	if err := admit.Err(); err != nil {
		return nil, false, fmt.Errorf("admission expired: %w", err)
	}
	// The slot comes first: waiting for it while holding the only lease
	// connection would refuse the change that holds the slot.
	releaseSlot, err := e.intentSlot(ctx, intent)
	if err != nil {
		return nil, false, err
	}
	if err := e.checkIntentStart(ctx, intent); err != nil {
		releaseSlot()
		return nil, false, err
	}
	releaseLease, leased, err := e.intentLease(ctx, intent, first)
	if err != nil {
		releaseSlot()
		return nil, false, err
	}
	return func() { releaseLease(); releaseSlot() }, leased, nil
}

// intentStatement is the SQL an intent runs: the gate request's, or the
// operator lease's for kinds that authorize themselves.
func intentStatement(intent ActionIntent) string {
	if intent.Request.SQL == "" && intent.TargetLease != nil {
		return intent.TargetLease.Intent
	}
	return intent.Request.SQL
}

func (e *Executor) intentSlot(ctx context.Context, intent ActionIntent) (func(), error) {
	switch {
	case intent.SlotHeld || e.borrowStart(ctx):
		return func() {}, nil
	case intent.WaitForSlot:
		return e.acquireDDLSlot(ctx)
	default:
		return e.tryDDLSlot()
	}
}

// tryDDLSlot takes a DDL slot only when one is free.
func (e *Executor) tryDDLSlot() (func(), error) {
	if e.ddlSem == nil {
		return func() {}, nil
	}
	select {
	case e.ddlSem <- struct{}{}:
		return func() { <-e.ddlSem }, nil
	default:
		return nil, ErrDDLSlotUnavailable
	}
}

// ddlTimeout is the statement timeout for executor DDL. It is never
// unlimited: an unset safety.ddl_timeout_seconds uses the default.
func (e *Executor) ddlTimeout() time.Duration {
	cfg, _, _ := e.policySnapshot()
	if cfg != nil && cfg.Safety.DDLTimeout() > 0 {
		return cfg.Safety.DDLTimeout()
	}
	return time.Duration(config.DefaultDDLTimeoutSeconds) * time.Second
}

// ApplyTimeout is the bound on one stage of Apply for a statement of the
// default timeout class (safety.ddl_timeout_seconds plus the grace). A
// typed run bounds its DDL-slot wait with it, and its owner uses it to
// tell a dead run from a slow one.
func (e *Executor) ApplyTimeout() time.Duration { return e.applyTimeoutFor("") }

// lockOption is the lock_timeout for one statement under an authorized
// decision: safety.lock_timeout_ms, capped by the policy's
// lock_duration_ceiling_ms for in-transaction statements (D1). Every
// statement an intent runs takes it, so the ceiling holds on every path
// through Apply. It also tags the session with the decision (audit-06).
func (e *Executor) lockOption(sql string, decision ActionPolicyDecision) DDLOption {
	lock := WithLockTimeout(e.lockTimeoutMS(sql, decision))
	tag := WithActionTag(decision.DecisionID)
	return func(o *ddlOpts) { lock(o); tag(o) }
}

func (e *Executor) lockTimeoutMS(sql string, decision ActionPolicyDecision) int {
	safety := config.DefaultLockTimeoutMs
	if cfg, _, _ := e.policySnapshot(); cfg != nil {
		safety = cfg.Safety.LockTimeout()
	}
	return ddlLockTimeoutMS(ActionTypeForSQL(sql), safety, decision.LockCeilingMS)
}

func (e *Executor) executeAuthorized(
	runCtx context.Context, intent ActionIntent, final ActionPolicyDecision,
) (int64, error) {
	identity, cancelCheck := e.approvalStage(runCtx, final)
	defer cancelCheck()
	if err := e.checkActionIdentity(identity); err != nil {
		return 0, err
	}
	final = e.rebuildDecision(runCtx, intent, final)
	if rebuildApproval(final) {
		return 0, &WithheldError{Decision: final, Reauthorized: true}
	}
	actionID, err := e.executeHeld(runCtx, intent, final)
	if err != nil || intent.Verify == nil {
		return actionID, err
	}
	return actionID, intent.Verify(runCtx, actionID)
}
