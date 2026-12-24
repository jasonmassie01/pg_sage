package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/selfbudget"
	"github.com/pg-sage/sidecar/internal/store"
)

// RunCycle is called after each analyzer cycle. It acts on the durable
// recommendations (C07): the analyzer's in-memory findings of the latest
// cycle are never the source, so a recommendation proposed earlier stays
// eligible when policy, trust or the window later permits it.
func (e *Executor) RunCycle(ctx context.Context, isReplica bool) {
	ctx, done := selfbudget.Process().TrackFor(ctx, "executor")
	defer done()
	e.resumeOnce.Do(func() {
		if err := e.resumeOrphanedMonitors(ctx); err != nil {
			e.logFn("executor", "resume rollback monitors: %v", err)
		}
	})
	if e.indexVerification != nil {
		e.resumeIndexVerification(ctx)
	}
	if !isReplica {
		if _, err := e.RecoverChanges(ctx); err != nil {
			e.logFn("executor", "reconcile approved changes: %v", err)
		}
		if err := e.ResumeIndexReplaces(ctx); err != nil {
			e.logFn("executor", "resume index replacements: %v", err)
		}
		// Every cycle, not once: a claim younger than the grace at startup,
		// or a terminal write lost while running, settles later.
		e.settleStuckRollbacks(ctx)
	}
	e.reconcileRecommendations(ctx)
	// Exposure remediations (fleetpol-02b): withdrawn in shadow mode in
	// every execution mode, proposed or run only in enforce mode.
	e.runExposureRemediations(ctx, isReplica)
	// Queue housekeeping runs in every mode: a proposal whose reason is
	// gone must not wait for an operator (dogfood round 2 item 5).
	if n, err := e.supersedeStaleApprovals(ctx); err != nil {
		e.logFn("executor", "supersede stale approvals: %v", err)
	} else if n > 0 {
		e.logFn("executor", "superseded %d queued proposal(s) whose reason is gone", n)
	}
	if err := e.settleKeptExpired(ctx); err != nil {
		e.logFn("executor", "%v", err)
	}
	// Scheduled approvals are people's decisions: they run in every mode,
	// and the gate re-checks each one (executor-disabled included).
	if !isReplica {
		e.RunScheduledApprovals(ctx)
	}
	// Manual mode and executor-disabled are hard background-action stops.
	if e.effectiveExecMode() == "manual" || !e.ExecutorEnabled() {
		return
	}
	e.pruneRecentActions()
	for _, c := range e.actionableRecommendations(ctx) {
		e.processCandidate(ctx, c, isReplica)
	}
}

// processFinding authorizes one recommendation's finding, then queues it
// for approval or runs it through Apply, which re-authorizes after its
// waits.
func (e *Executor) processFinding(
	ctx context.Context, f analyzer.Finding, isReplica bool,
	cand *recommendation.Candidate,
) {
	// The upgrade plan owns the dependencies. Its findings are never free-standing.
	if f.Category == "post_upgrade" || f.RecommendedSQL == "" || e.unusedDropRefused(ctx, f) {
		return
	}
	if err := prepareFindingRollback(&f); err != nil {
		e.logFn("executor", "refused %q: %v", f.Title, err)
		return
	}
	// The read-only skips run before the gate, which records a decision
	// (dogfood lifeos: a skipped candidate still wrote one every cycle).
	if e.isCascadeCooldown(f.ObjectIdentifier) {
		return
	}
	findingID := e.lookupFindingID(ctx, f)
	if e.withheldBeforeGate(ctx, f, findingID) {
		return
	}
	f, ok := e.gateFinding(ctx, f, findingID, cand)
	if !ok || e.indexDropRefused(ctx, f) {
		return
	}
	f, ok = e.answerFinding(ctx, f)
	if !ok {
		return
	}
	// Keep a blocked question visible with a remedy, never execute it.
	if report := e.ReviewAccess(ctx, f.RecommendedSQL); report != nil {
		f = withApprovalReason(f, report.Reason)
	}
	decision := e.evaluateFindingPolicy(ctx, f, isReplica)
	e.recordShadow(ctx, findingRequest(f, isReplica), f, findingID, cand, decision)
	switch decision.Decision {
	case PolicyDecisionExecute:
	case PolicyDecisionQueueApproval:
		e.queueFinding(ctx, f, findingID, decision, cand)
		return
	default:
		// Blocked, observe-only and parked verdicts are recorded; the next
		// cycle evaluates the candidate again, Apply must not (lifeos: a
		// park fell through to Apply and was evaluated twice per cycle).
		return
	}
	e.applyFinding(ctx, f, findingID, isReplica, cand, decision)
}

func (e *Executor) applyFinding(
	ctx context.Context, f analyzer.Finding, findingID int64, isReplica bool,
	cand *recommendation.Candidate, decision ActionPolicyDecision,
) {
	if e.recentlyRolledBack(ctx, findingID) {
		e.logFn("executor", "skipping %q — rolled back recently (cooldown)", f.Title)
		e.releaseBudget(ctx, decision.DecisionID)
		if ActionTypeForSQL(f.RecommendedSQL) == "create_index_concurrently" {
			f = withApprovalReason(f, "A recent index build for this finding was undone.")
			e.queueFinding(ctx, f, findingID, decision, cand)
			return
		}
		return
	}
	intent := e.findingIntent(f, findingID, isReplica, cand)
	intent.FirstDecision = &decision
	_, err := e.Apply(ctx, intent)
	var held *WithheldError
	if errors.As(err, &held) && rebuildApproval(held.Decision) {
		e.queueFinding(ctx, withApprovalReason(f, held.Decision.Detail), findingID, held.Decision, cand)
		return
	}
	err = e.undoLostDrop(ctx, err, false) // it logs what it did
	if errors.Is(err, ErrDDLSlotUnavailable) || StartHoldCode(err) != "" {
		e.logFn("executor", "%v, skipping %s", err, f.RecommendedSQL)
	}
}

// gateFinding is f as the gate, the shadow and the queue must all see it:
// with its open finding's current evidence (the revision's is immutable),
// and marked approval_required when its VACUUM targets a partitioned
// parent (vacuum-01) or its step cannot be verified (lab-01c). ok is
// false for a stale VACUUM finding whose table no longer exists.
func (e *Executor) gateFinding(
	ctx context.Context, f analyzer.Finding, findingID int64,
	cand *recommendation.Candidate,
) (analyzer.Finding, bool) {
	f = e.currentGateEvidence(ctx, f, findingID, cand)
	f, stale := e.guardVacuumTarget(ctx, f)
	return e.guardUnverifiable(ctx, f), !stale
}

// withheldBeforeGate reports the read-only skips after the finding lookup:
// an unknown finding, retries exhausted, anti-oscillation (an object that
// keeps reverting externally stops being re-applied), a parked withhold,
// or a CREATE INDEX an existing index already covers.
func (e *Executor) withheldBeforeGate(
	ctx context.Context, f analyzer.Finding, findingID int64,
) bool {
	return findingID <= 0 || e.exceedsMaxRetries(ctx, findingID) ||
		e.exceedsOscillationLimit(ctx, f, findingID) ||
		e.parkedWithhold(ctx, f, findingID) || e.skipCoveredCreate(ctx, f, findingID)
}

// findingIntent routes a background finding through Apply. A denied change
// lease is recorded as a failed action, as before.
func (e *Executor) findingIntent(
	f analyzer.Finding, findingID int64, isReplica bool,
	cand *recommendation.Candidate,
) ActionIntent {
	lease := f
	return ActionIntent{
		Request: findingRequest(f, isReplica), Lease: &lease,
		Execute: func(ctx context.Context, decision ActionPolicyDecision) (int64, error) {
			return e.runAuthorizedFinding(ctx, f, findingID, decision, cand)
		},
		Refused: func(ctx context.Context, decisionID int64, err error) {
			before := e.snapshotBeforeState(ctx, targetQueryIDs(f))
			e.logRefusedAction(ctx, f, findingID, before, decisionID, err)
			e.logFn("executor", "DDL lease denied for %q: %v", f.Title, err)
		},
	}
}

// queueFinding proposes a finding for operator approval unless an equal
// proposal is pending or was recently rejected.
func (e *Executor) queueFinding(
	ctx context.Context, f analyzer.Finding, findingID int64,
	decision ActionPolicyDecision, cand *recommendation.Candidate,
) {
	if e.actionStore == nil {
		e.logFn("executor", "cannot queue %q: action store unavailable", f.Title)
		return
	}
	if e.pendingApproval(ctx, f, findingID) || e.recentlyRejected(ctx, f, findingID) {
		return
	}
	proposal := f
	proposal.ActionRisk = decision.RiskTier
	if e.permissions != nil {
		ctx = store.WithQueueDecision(ctx, decision.DecisionID)
	}
	queueID, err := e.proposeForApproval(ctx, int(findingID), proposal, cand)
	if err != nil {
		e.logFn("executor", "failed to queue %q for approval: %v", f.Title, err)
		return
	}
	e.logFn("executor", "queued %q for approval", f.Title)
	e.requestApproval(ctx, f.Title, f.RecommendedSQL, decision.RiskTier,
		decision.DecisionID, queueID)
}

// pendingApproval reports an unresolved proposal for the finding or its SQL.
// A failed check counts as pending: never queue a duplicate blind.
func (e *Executor) pendingApproval(
	ctx context.Context, f analyzer.Finding, findingID int64,
) bool {
	if checker, ok := e.actionStore.(PendingActionChecker); ok {
		pending, err := checker.HasPendingForFinding(ctx, int(findingID))
		if err != nil {
			e.logFn("executor", "failed to check pending approval for %q: %v", f.Title, err)
			return true
		}
		if pending {
			return true
		}
	}
	checker, ok := e.actionStore.(PendingActionSQLChecker)
	if !ok {
		return false
	}
	pending, err := checker.HasPendingForSQL(ctx, f.RecommendedSQL)
	if err != nil {
		e.logFn("executor", "failed to check duplicate approval SQL for %q: %v",
			f.Title, err)
		return true
	}
	return pending
}

// recentlyRejected reports an operator rejection of the finding or its SQL
// within the cascade cooldown. A failed check counts as rejected.
func (e *Executor) recentlyRejected(
	ctx context.Context, f analyzer.Finding, findingID int64,
) bool {
	if e.permissions != nil {
		state, err := e.priorAnswer(ctx, f.RecommendedSQL, f.Severity)
		if err != nil {
			e.logFn("executor", "read prior answer: %v", err)
			return true
		}
		if state != "" {
			return state == "not_now" || state == "never_here"
		}
	}
	checker, ok := e.actionStore.(RejectedActionChecker)
	if !ok {
		return false
	}
	cooldown := e.cascadeCooldown()
	rejected, err := checker.HasRecentlyRejectedForFinding(ctx, int(findingID), cooldown)
	if err != nil {
		e.logFn("executor", "failed to check rejected approval for %q: %v", f.Title, err)
		return true
	}
	if rejected {
		return true
	}
	rejected, err = checker.HasRecentlyRejectedForSQL(ctx, f.RecommendedSQL, cooldown)
	if err != nil {
		e.logFn("executor", "failed to check rejected approval SQL for %q: %v",
			f.Title, err)
		return true
	}
	return rejected
}

// runAuthorizedFinding runs one authorized finding while Apply holds its
// change lease and DDL slot, records it, and starts its verification. The
// recommendation is claimed right before its SQL runs and its outcome is
// recorded with the action. It returns the action_log id (0 when load
// admission withheld the build or another worker holds the claim).
func (e *Executor) runAuthorizedFinding(
	ctx context.Context, f analyzer.Finding, findingID int64,
	decision ActionPolicyDecision, cand *recommendation.Candidate,
) (int64, error) {
	decisionID := decision.DecisionID
	beforeState := e.approvalSnapshot(ctx, decision, targetQueryIDs(f))
	if refusal := e.findingRefusal(f); refusal != nil {
		return e.logRefusedAction(ctx, f, findingID, beforeState, decisionID, refusal), refusal
	}
	admit, cancel := e.approvalStage(ctx, decision)
	defer cancel()
	if err := e.retireStaleApprovals(admit, f, findingID, decisionID, cand); err != nil {
		return 0, err
	}
	var verified verifiedIndexAction
	verifiedCreate := categorizeAction(f.RecommendedSQL) == "create_index"
	if verifiedCreate {
		var err error
		verified, err = e.admitVerifiedCreate(admit, &f, beforeState, findingID, decisionID)
		if isAdmissionWithheld(err) {
			return 0, err // recorded once per finding and reason; stays retryable
		}
		if err != nil {
			e.logFn("executor", "withheld unverifiable CREATE INDEX %q: %v", f.Title, err)
			markContentBoundWithhold(f, beforeState, err)
			return e.logRefusedAction(ctx, f, findingID, beforeState, decisionID, err), err
		}
	}
	a, err := e.admitAnalyze(admit, f.RecommendedSQL, f.ObjectIdentifier, f.Detail, decision)
	if err != nil {
		return 0, err
	}
	if a != nil {
		beforeState["analyze_admission"] = *a
	}
	claim, err := e.claimCandidate(admit, cand, decisionID)
	if err != nil {
		e.logFn("executor", "skipping %q: %v", f.Title, err)
		return 0, err
	}
	return e.applyClaimed(ctx, f, findingID, beforeState, decision, claim, verifiedCreate, verified)
}

// prepareClaimed captures what the finding's undo needs and checks an index
// drop against the catalog, within the preflight bound of the decision.
func (e *Executor) prepareClaimed(ctx context.Context, f *analyzer.Finding,
	beforeState map[string]any, decision ActionPolicyDecision) (*configChange, *indexDrop,
	error) {
	prepare, done := e.approvalStage(ctx, decision)
	defer done()
	config, err := e.prepareFinding(prepare, f, beforeState)
	var drop *indexDrop
	if err == nil {
		drop, err = e.planIndexDrop(prepare, f.RecommendedSQL, f.Category, f.Detail)
	}
	if err == nil {
		f.RollbackSQL, err = drop.undoOr(prepare, f.RollbackSQL)
	}
	if err != nil && prepare.Err() != nil {
		err = errors.Join(err, prepare.Err())
	}
	return config, drop, err
}

func (e *Executor) applyClaimed(ctx context.Context, f analyzer.Finding, findingID int64,
	beforeState map[string]any, decision ActionPolicyDecision, claim *recommendation.Claim,
	verifiedCreate bool, verified verifiedIndexAction) (int64, error) {
	decisionID := decision.DecisionID
	config, drop, execErr := e.prepareClaimed(ctx, &f, beforeState, decision)
	runCtx := drop.begin(ctx, beforeState)
	if execErr == nil {
		execErr = e.startApprovedAttempt(ctx, findingID, f.RecommendedSQL, f.RollbackSQL,
			beforeState, decision, claim)
	}
	if needsReconciliation(execErr) || errors.Is(execErr, ErrLockNotAvailable) ||
		errors.Is(execErr, context.DeadlineExceeded) ||
		errors.Is(execErr, context.Canceled) {
		e.logFn("executor", "withheld finding %d: %v", findingID, execErr)
		settle, stop := e.approvalStage(context.WithoutCancel(ctx), decision)
		defer stop()
		e.settleClaim(settle, claim, 0, execErr)
		return 0, execErr
	}
	if execErr == nil {
		execErr = e.runFindingSQLRecorded(runCtx, f, decision, beforeState)
	}
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if verifiedCreate && execErr == nil {
		e.recordCreatedIndexIdentity(clean, verified.IndexName, beforeState)
	}
	actionID, err := e.recordClaimedAction(clean, f, findingID, beforeState, decisionID,
		execErr, claim)
	if err != nil {
		return 0, err
	}
	e.settleClaim(clean, claim, actionID, execErr)
	if !e.reportClaimed(ctx, clean, f, actionID, execErr, beforeState) {
		return actionID, execErr
	}
	if err := drop.lostCopy(actionID, f.RollbackSQL); err != nil {
		return actionID, err
	}
	switch {
	case verifiedCreate:
		e.watchVerifiedCreate(ctx, verified, actionID)
	case e.settleConfigChange(ctx, actionID, config):
		e.monitorFinding(ctx, f, actionID)
	}
	return actionID, nil
}

// prepareAndRunFinding runs the finding's SQL. For a config change it
// first captures the prior state and replaces the proposed rollback with
// the one that restores it (G-P0-1); without a faithful rollback the
// change does not run, and the attempt fails like any other. A DROP
// INDEX's re-create rollback is re-rendered under the pinned search_path.
func (e *Executor) prepareAndRunFinding(
	ctx context.Context, f *analyzer.Finding, beforeState map[string]any,
	decision ActionPolicyDecision,
) (*configChange, error) {
	config, err := e.prepareFinding(ctx, f, beforeState)
	if err != nil {
		return nil, err
	}
	return config, e.runFindingSQLRecorded(ctx, *f, decision, beforeState)
}

func (e *Executor) prepareFinding(ctx context.Context, f *analyzer.Finding,
	beforeState map[string]any) (*configChange, error) {
	if err := captureRetirement(f.RecommendedSQL, f.RollbackSQL, f.Detail, beforeState); err != nil {
		return nil, err
	}
	config, err := e.prepareConfigChange(ctx, f.RecommendedSQL)
	if err != nil {
		e.logFn("executor", "refused config change %q: %v", f.Title, err)
		return nil, err
	}
	if f.RollbackSQL, err = e.pinDropRollback(ctx, f.RecommendedSQL, f.RollbackSQL); err != nil {
		return nil, err
	}
	if config != nil {
		f.RollbackSQL = config.rollbackSQL
		config.record(beforeState)
	}
	e.predictAction(ctx, f.RecommendedSQL, f.Detail, beforeState)
	if ctx.Err() == context.DeadlineExceeded {
		beforeState["prediction_timed_out"] = true
	}
	return config, nil
}

// findingRefusal is a reason never to run the finding unattended: backend
// signals need an operator approval and the evidence-matched signal path,
// and managed providers change configuration through their own API.
func (e *Executor) findingRefusal(f analyzer.Finding) error {
	if IsIndexReplaceSQL(f.RecommendedSQL) {
		return ErrReplaceApprovalRequired
	}
	if exposureActionType(f.RecommendedSQL) != "" {
		return errExposureTypedOnly // only the exposure producer runs these
	}
	if _, _, isSignal := parseBackendSignal(f.RecommendedSQL); isSignal {
		e.logFn("executor", "refused autonomous backend signal %q", f.Title)
		return ErrBackendApprovalRequired
	}
	if isAlterSystem(f.RecommendedSQL) && isManagedProvider(e.cfg.CloudEnvironment) {
		param := configParamFromSQL(f.RecommendedSQL)
		guidance := managedConfigGuidance(e.cfg.CloudEnvironment, param)
		e.logFn("executor", "%s", guidance)
		return fmt.Errorf("%s", guidance)
	}
	return nil
}
