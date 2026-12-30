package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

var (
	ErrFindingNotActionable = errors.New("finding not found or not actionable")
	ErrFindingSQLMismatch   = errors.New("sql does not match finding recommendation")
)

// ExecuteManual runs a specific SQL action outside the normal cycle.
// Used for manual "Take Action" and approved queue items.
// Returns the action_log ID.
//
// The caller's context only bounds the wait for a shared DDL slot. Once a
// slot is held, the action runs through Apply on a context detached from the
// caller (an HTTP request) with an explicit deadline, so a client disconnect
// cannot cancel CREATE INDEX CONCURRENTLY half way and leave an INVALID
// index with no action_log row.
func (e *Executor) ExecuteManual(
	ctx context.Context,
	findingID int, sql, rollbackSQL string,
	approvedBy *int,
) (int64, error) {
	if err := RejectSignalRollback(rollbackSQL); err != nil {
		return 0, err
	}
	if IsIndexReplaceSQL(sql) {
		return e.ExecuteIndexReplace(ctx, findingID, sql, rollbackSQL, approvedBy)
	}
	if err := ValidateExecutorSQL(sql); err != nil {
		return 0, fmt.Errorf("SQL validation: %w", err)
	}
	rollbackSQL, err := manualRollbackSQL(sql, rollbackSQL)
	if err != nil {
		return 0, err
	}
	if err := e.ReadyToStart(ctx, sql); err != nil {
		return 0, err
	}
	release, err := e.manualSlot(ctx, sql)
	if err != nil {
		return 0, err
	}
	defer release()
	runCtx, cancel := e.detachedDDLContext(ctx, sql)
	defer cancel()
	finding, err := e.operatorPreflight(runCtx, findingID, sql)
	if err != nil {
		return 0, err
	}
	sql = finding.operation(sql)
	if finding.generation != "" && (approvedBy == nil || *approvedBy <= 0) {
		return 0, ErrBackendApprovalRequired
	}
	run := &manualRun{executor: e, findingID: findingID, sql: sql,
		generation: finding.generation, drop: finding.drop,
		rollbackSQL: rollbackSQL, detail: finding.detail, approvedBy: approvedBy}
	actionID, err := e.Apply(runCtx, ActionIntent{
		Authorize: func(ctx context.Context) (ActionPolicyDecision, error) {
			decision, err := e.authorizeOperatorAction(ctx, sql, findingID, approvedBy)
			return standingPolicyDecision(decision), err
		},
		TargetLease: operatorLease(sql, approvedBy),
		SlotHeld:    true, Execute: run.execute, Verify: run.verify,
	})
	return actionID, e.undoLostDrop(runCtx, err, true)
}

// manualSlot takes the one place for a running change. Ending or
// cancelling a session takes none: it may be what holds the change up.
func (e *Executor) manualSlot(ctx context.Context, sql string) (func(), error) {
	if _, _, signal := parseBackendSignal(sql); signal {
		return func() {}, nil
	}
	return e.waitForChange(ctx)
}

// Refuse before opening a claim. Repeat the binding under the lease.
func (e *Executor) operatorPreflight(ctx context.Context, findingID int,
	sql string) (manualFinding, error) {
	check, cancel := e.approvalStage(ctx, ActionPolicyDecision{})
	defer cancel()
	if err := e.checkManagedDatabaseSetting(check, sql); err != nil {
		return manualFinding{}, err
	}
	preview := e.explainOperatorAction(check, sql)
	if preview.Decision != PolicyDecisionExecute {
		return manualFinding{}, fmt.Errorf("policy refused operator action: %s",
			humanPolicyReason(preview))
	}
	read, stop := e.approvalStage(ctx, preview)
	defer stop()
	finding, err := e.verifyManualFinding(read, findingID, sql)
	if err != nil {
		return manualFinding{}, err
	}
	if err := e.checkManualUnusedEvidence(read, finding); err != nil {
		return manualFinding{}, err
	}
	// Before the lease: a default pool then still has a connection free.
	finding.drop, err = e.planIndexDrop(read, sql, finding.category, detailMap(finding.detail))
	return finding, err
}

// detachedDDLContext outlives the caller (an HTTP request) but never the
// execution deadline of sql's timeout class.
func (e *Executor) detachedDDLContext(
	ctx context.Context, sql string,
) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), e.applyTimeoutFor(sql))
}

// manualRun carries one operator-approved action from execution to its
// rollback monitor.
type manualRun struct {
	executor    *Executor
	findingID   int
	sql         string
	rollbackSQL string
	detail      json.RawMessage
	generation  string
	approvedBy  *int
	// drop is the checked index drop, nil for any other statement (CHG-04).
	drop *indexDrop
	// covered marks a CREATE INDEX an existing valid index already covers:
	// recorded as done, with nothing to monitor.
	covered bool
	// claim is the recommendation this action applies, when there is one.
	claim *recommendation.Claim
	// config is the captured prior state of a config change (G-P0-1).
	config *configChange
	// exposureReaders are a revoke's reader calls at its run (fleetpol-02b).
	exposureReaders map[int64]int64
}

// execute claims the recommendation the operator's SQL applies (the
// action is its approval; a lost race or a revised recommendation stops
// here), runs it and settles the claim.
func (r *manualRun) execute(
	ctx context.Context, decision ActionPolicyDecision,
) (int64, error) {
	admit, cancelAdmission := r.executor.approvalStage(ctx, decision)
	defer cancelAdmission()
	if err := r.executor.verifyQueuedDecision(admit, r.approvedBy); err != nil {
		return 0, err
	}
	if err := r.executor.checkAttempt(admit, r.findingID); err != nil {
		return 0, earlierAttemptRefusal(err)
	}
	finding, err := r.executor.verifyManualFinding(admit, r.findingID, r.sql)
	if err != nil {
		return 0, err
	}
	if r.drop != nil && string(r.detail) != string(finding.detail) {
		return 0, &IndexDropRefusal{Late: true,
			Sentence: "The index evidence changed. Check the finding again."}
	}
	if finding.generation != r.generation {
		return 0, reviewSignalAgain()
	}
	a, err := r.executor.admitAnalyze(admit, r.sql, finding.ident,
		detailMap(finding.detail), decision)
	if err != nil {
		return 0, err
	}
	claim, err := r.executor.claimOperator(admit, r.findingID, r.sql, r.approvedBy, r.generation)
	if err != nil {
		return 0, err
	}
	r.claim = claim
	actionID, err := r.run(ctx, decision, a)
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	r.executor.settleClaim(clean, claim, actionID, err)
	return actionID, err
}

// run re-checks the hard stops, runs the operator's SQL and records it.
func (r *manualRun) run(
	ctx context.Context, decision ActionPolicyDecision, a *analyzeAdmission,
) (int64, error) {
	e, decisionID := r.executor, decision.DecisionID
	beforeState := e.approvalSnapshot(ctx, decision, nil)
	if a != nil {
		beforeState["analyze_admission"] = *a
	}
	pre, cancelPre := e.approvalStage(ctx, decision)
	defer cancelPre()
	if categorizeAction(r.sql) == "create_index" {
		done, actionID, err := e.prepareManualCreateIndex(
			pre, r.findingID, r.sql, r.rollbackSQL, beforeState, r.approvedBy, decisionID)
		if err != nil || done {
			r.covered = done
			return actionID, err
		}
	}
	if err := e.manualMutationBlock(pre); err != nil {
		return 0, err
	}
	var err error
	r.rollbackSQL, err = r.drop.undoOr(pre, r.rollbackSQL)
	if err != nil {
		return 0, err
	}
	if err := r.prepareConfig(pre, beforeState); err != nil {
		return 0, errors.Join(err, pre.Err())
	}
	detail := detailMap(r.detail)
	if err := captureRetirement(r.sql, r.rollbackSQL, detail, beforeState); err != nil {
		return 0, err
	}
	e.predictAction(pre, r.sql, detail, beforeState)
	if pre.Err() == context.DeadlineExceeded {
		beforeState["prediction_timed_out"] = true
	}
	runCtx := r.drop.begin(ctx, beforeState)
	err = e.startApprovedAttempt(ctx, int64(r.findingID), r.sql, r.rollbackSQL,
		beforeState, decision, r.claim)
	if err != nil {
		return 0, err
	}
	execErr := e.runManualSQL(runCtx, r.findingID, r.sql, r.detail, r.approvedBy, decision,
		beforeState)
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return r.settle(clean, beforeState, execErr, decisionID)
}

func (r *manualRun) settle(ctx context.Context, beforeState map[string]any,
	execErr error, decisionID int64) (int64, error) {
	e := r.executor
	if execErr == nil && r.rollbackSQL != "" {
		if schema, _, name, _, ok := parsedIndex(r.sql); ok {
			e.recordCreatedIndexIdentity(ctx, pgx.Identifier{schema, name}.Sanitize(), beforeState)
		}
	}
	r.exposureReaders = takeExposureReaders(beforeState)
	if rollback := exposureRollbackSQL(beforeState); rollback != "" {
		r.rollbackSQL = rollback // the exact re-GRANT of what was revoked
	}
	actionID, err := e.recordManualAction(ctx, r.findingID, r.sql, r.rollbackSQL,
		beforeState, execErr, r.approvedBy, decisionID, r.claim)
	if err != nil {
		return 0, err
	}
	if execErr != nil {
		if _, ok := queuedValidation(ctx); ok {
			return actionID, fmt.Errorf("executing SQL: %w", execErr)
		}
		return 0, fmt.Errorf("executing SQL: %w", execErr)
	}
	if _, ok := queuedValidation(ctx); ok {
		return actionID, nil
	}
	e.recordExposureRemediation(ctx, actionID, beforeState)
	e.recordPrediction(ctx, actionID, beforeState)
	return actionID, nil
}

// verify starts the verification monitor or verifies the action at once.
func (r *manualRun) verify(ctx context.Context, actionID int64) error {
	if r.covered {
		return nil
	}
	r.executor.notifyPostDDL(ctx, r.sql)
	if _, ok := queuedValidation(ctx); ok {
		return nil // The locked catalog check settled with the action receipt.
	}
	if err := r.drop.lostCopy(actionID, r.rollbackSQL); err != nil {
		return err
	}
	if run := statisticsRun(ctx); run != nil {
		if err := mergeAfterState(ctx, r.executor.pool, actionID, "sre_maintenance", map[string]any{
			"structural_verification": "built", "statistics_oid": run.ObjectOID,
			"workload_benefit": "unproven", "incident_recovery": "unproven",
			"analyze_restorable": false,
		}); err != nil {
			return err
		}
		r.executor.verifyImmediate(ctx, actionID) // no performance measurement: no value/autonomy credit
		return nil
	}
	if r.watchExposureRevoke(ctx, actionID) {
		return nil
	}
	if r.executor.settleConfigChange(ctx, actionID, r.config) {
		r.executor.finishManualAction(ctx, actionID, r.sql, r.rollbackSQL)
	}
	return nil
}

// prepareManualCreateIndex refuses a build over an INVALID index of the
// same name and short-circuits when a valid index already covers the
// columns.
func (e *Executor) prepareManualCreateIndex(
	ctx context.Context, findingID int, sql, inverse string,
	beforeState map[string]any, approvedBy *int, decisionID int64,
) (bool, int64, error) {
	if err := checkIndexRollback(sql, inverse); err != nil {
		return true, 0, err
	}
	if err := e.refuseUnboundRemnant(ctx, sql); err != nil {
		return true, 0, err
	}
	covering, err := e.coveringIndex(ctx, sql)
	exists := covering != ""
	if err != nil {
		return true, 0, fmt.Errorf("checking existing index coverage: %w", err)
	}
	if !exists {
		return false, 0, nil
	}
	if err := e.manualMutationBlock(ctx); err != nil {
		return true, 0, err
	}
	if err := checkPlanPreflight(ctx, beforeState); err != nil {
		return true, 0, err
	}
	if a, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction); ok && pilotStep(a) {
		return true, 0, fmt.Errorf("%w: index already covered", errTargetChanged)
	}
	if err := e.captureEffectTarget(ctx, sql, beforeState); err != nil {
		return true, 0, err
	}
	beforeState["covered_by"] = covering
	actionID, err := e.recordManualAction(ctx, findingID, sql, "",
		beforeState, nil, approvedBy, decisionID, nil)
	if err != nil {
		return true, 0, err
	}
	if actionID > 0 {
		settleOutcome(ctx, e.pool, coveredIndexOutcome(actionID), e.logFn)
	}
	return true, actionID, nil
}

// runManualSQL runs an operator-approved statement under the decision's
// lock timeout (the policy lock ceiling caps in-transaction statements).
func (e *Executor) runManualSQL(
	ctx context.Context, findingID int, sql string,
	findingDetail json.RawMessage, approvedBy *int, decision ActionPolicyDecision,
	beforeState map[string]any,
) error {
	if a, ok := queuedValidation(ctx); ok {
		return e.executeValidation(ctx, a, beforeState, decision)
	}
	if _, _, isSignal := parseBackendSignal(sql); isSignal {
		return e.executeApprovedBackendSignal(ctx, sql, findingDetail, approvedBy)
	}
	if categorizeAction(sql) == "analyze" {
		return e.executeAnalyze(ctx, sql, beforeState, decision)
	}
	if categorizeAction(sql) == "create_statistics" {
		return e.execStatisticsRecorded(ctx, sql, e.ddlTimeoutFor(sql),
			beforeState, e.lockOption(sql, decision))
	}
	if err := e.checkGUCValueSafety(ctx, sql); err != nil {
		return err
	}
	if roleBudgetActionType(sql) != "" {
		return e.execRoleBudget(ctx, sql, beforeState, e.ddlTimeoutFor(sql),
			e.lockTimeoutMS(sql, decision))
	}
	if exposureActionType(sql) != "" {
		return e.execExposureManual(ctx, findingID, sql, beforeState,
			e.lockTimeoutMS(sql, decision))
	}
	lock := e.lockOption(sql, decision)
	if ActionTypeForSQL(sql) == "retire_query_hint" {
		return e.removeHint(ctx, sql, beforeState, lock)
	}
	if statementRunsTopLevel(sql) {
		return e.execConcurrentDDL(ctx, sql, beforeState, lock)
	}
	return ExecInTransaction(ctx, e.actionDB(), sql, e.ddlTimeoutFor(sql), lock)
}

// finishManualAction starts the verification monitor (whose revert is a
// recorded rollback decision of the standing gate) or verifies the action
// at once.
func (e *Executor) finishManualAction(ctx context.Context, actionID int64, sql,
	rollbackSQL string) {
	if actionID <= 0 {
		return
	}
	if rollbackSQL == "" && !monitoredWithoutRollback(sql) {
		e.verifyImmediate(ctx, actionID)
		return
	}
	monitorCfg := e.actionRollbackConfig(actionID, sql)
	rollbackSQL = storedRollbackSQL(sql, rollbackSQL) // a drop's restore, as recorded
	e.startRollbackMonitor(func() {
		MonitorAndRollback(context.WithoutCancel(ctx), e.pool, actionID, rollbackSQL,
			monitorCfg, e.logFn, e.shutdownCh)
	})
}

func (e *Executor) manualMutationBlock(ctx context.Context) error {
	cfg, _, enabled := e.policySnapshot()
	if !enabled {
		return fmt.Errorf("executor is disabled")
	}
	if cfg == nil {
		return fmt.Errorf("execution policy is unavailable")
	}
	if e.permissions != nil {
		row, err := e.permissions.Read(ctx)
		if err != nil {
			return fmt.Errorf("cannot confirm permission: %w", err)
		}
		if row.Level == "watch" {
			return fmt.Errorf("Watch only is on. Review permission in Settings")
		}
		cfg.Trust.Level = permissionTrust(row, cfg.Trust.Level)
	}
	if cfg.Trust.Level == "observation" {
		return fmt.Errorf("observation trust is cases only")
	}
	if cfg.Trust.Level != "advisory" && cfg.Trust.Level != "autonomous" {
		return fmt.Errorf("unknown trust level")
	}
	return e.stopRefusal(ctx)
}

// manualFinding is the open finding an operator action applies.
type manualFinding struct {
	drop       *indexDrop
	generation string
	detail     json.RawMessage
	category   string
	ident      string
	storedSQL  string
}

func (f manualFinding) operation(fallback string) string {
	if f.storedSQL != "" {
		return f.storedSQL
	}
	return fallback // Typed exposure remediations have no legacy SQL.
}

func (e *Executor) verifyManualFinding(ctx context.Context, findingID int,
	sql string) (manualFinding, error) {
	if exposureActionType(sql) != "" {
		f, _, err := e.exposureManualFinding(ctx, findingID, sql)
		return f, err
	}
	var recommendedSQL *string
	var savedUndo string
	var f manualFinding
	err := e.pool.QueryRow(ctx,
		`/* pg_sage executor */ SELECT recommended_sql, detail, category,
           object_identifier, COALESCE(rollback_sql,'')
		   FROM sage.findings
		  WHERE id = $1
		    AND status = 'open'
		    AND acted_on_at IS NULL
		    AND resolved_at IS NULL`,
		findingID,
	).Scan(&recommendedSQL, &f.detail, &f.category, &f.ident, &savedUndo)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return manualFinding{}, ErrFindingNotActionable
		}
		return manualFinding{}, fmt.Errorf("checking finding %d: %w", findingID, err)
	}
	if expected, ok := ctx.Value(savedUndoKey{}).(string); ok && expected != savedUndo {
		return manualFinding{}, ErrFindingUndo
	}
	if err := validateSREStatisticsFinding(ctx, f.category, f.detail, sql); err != nil {
		return manualFinding{}, err
	}
	if err := e.checkValidationFinding(ctx, findingID, sql, savedUndo, f); err != nil {
		return manualFinding{}, err
	}
	if recommendedSQL == nil || *recommendedSQL == "" || *recommendedSQL != sql {
		return manualFinding{}, ErrFindingSQLMismatch
	}
	if err := e.checkUpgradeFinding(ctx, findingID, f, sql); err != nil {
		return manualFinding{}, err
	}
	if f.category == "plan_proposal" {
		if err := requirePlanProposal(ctx, findingID, f.detail); err != nil {
			return manualFinding{}, err
		}
	}
	f.storedSQL = *recommendedSQL
	f.generation, err = e.reviewedSignal(ctx, sql, f)
	return f, err
}
