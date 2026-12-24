package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/value"
	"github.com/pg-sage/sidecar/internal/verify"
)

type correlatedVerifyEngine interface {
	OKToApplyNow(context.Context) (verify.Admission, error)
	Watch(context.Context, verify.WatchRequest) (verify.Verdict, error)
	ResumeDueResults(context.Context) ([]verify.ResumeResult, error)
}

type postgresIndexVerifier struct {
	engine correlatedVerifyEngine
	exec   *Executor
}

func (v *postgresIndexVerifier) OKToApplyNow(
	ctx context.Context,
) (verify.Admission, error) {
	return v.engine.OKToApplyNow(ctx)
}

func (v *postgresIndexVerifier) Watch(
	ctx context.Context, request verify.WatchRequest,
) (verify.Verdict, error) {
	return v.engine.Watch(ctx, request)
}

func (v *postgresIndexVerifier) ResumeDue(
	ctx context.Context,
) ([]resumedIndexVerification, error) {
	results, err := v.engine.ResumeDueResults(ctx)
	resumed := make([]resumedIndexVerification, 0, len(results))
	for _, result := range results {
		// One action's missing rollback SQL must not withhold the others'
		// verdicts: it is reported, and its claim lease retries it.
		rollbackSQL, lookupErr := v.rollbackSQL(ctx, result.ActionID)
		if lookupErr != nil {
			err = errors.Join(err, lookupErr)
			continue
		}
		resumed = append(resumed, resumedIndexVerification{
			ActionID: result.ActionID, RollbackSQL: rollbackSQL,
			Verdict: result.Verdict,
		})
	}
	return resumed, err
}

func (v *postgresIndexVerifier) rollbackSQL(
	ctx context.Context, actionID int64,
) (string, error) {
	var rollbackSQL string
	err := v.exec.pool.QueryRow(ctx, `SELECT COALESCE(rollback_sql, '')
		FROM sage.action_log WHERE id=$1`, actionID).Scan(&rollbackSQL)
	if err != nil {
		return "", fmt.Errorf("load rollback SQL for action %d: %w", actionID, err)
	}
	if strings.TrimSpace(rollbackSQL) == "" {
		return "", fmt.Errorf("action %d has no rollback SQL", actionID)
	}
	return rollbackSQL, nil
}

type executorIndexActions struct {
	exec *Executor
}

func (a *executorIndexActions) Apply(
	context.Context, verifiedIndexAction,
) (int64, error) {
	return 0, errors.New("executor applies index DDL before starting its watch")
}

func (a *executorIndexActions) Retain(
	ctx context.Context, actionID int64, verdict verify.Verdict,
) error {
	if !verdict.Retain || verdict.Revert {
		return errors.New("superseded cleanup requires an unambiguous retained verdict")
	}
	settleOutcome(ctx, a.exec.pool, a.exec.engineOutcome(ctx, actionID, verdict), a.exec.logFn)
	// ADV-03 will separate physical retention from measured improvement.
	if verdict.Outcome != verify.OutcomeImproved {
		return nil
	}
	_, err := value.NewService(value.NewPostgresRepository(a.exec.pool)).
		CreditVerifiedAction(ctx, actionID)
	if err != nil && !errors.Is(err, value.ErrToilModelUnavailable) {
		return fmt.Errorf("credit verified action %d: %w", actionID, err)
	}
	return a.exec.cleanupRetainedIndex(ctx, actionID)
}

// Revert drops the index this action created. It proves identity first:
// the recorded OID must still own the name. Until the revert effect
// succeeds the durable verification stays open and is retried.
func (a *executorIndexActions) Revert(
	ctx context.Context, actionID int64, _ string, verdict verify.Verdict,
) error {
	exec := a.exec
	if err := checkRecoveryAttempt(ctx, exec.pool, actionID); err != nil {
		return err
	}
	recordVerdict(ctx, exec.pool, exec.engineOutcome(ctx, actionID, verdict), exec.logFn)
	switch stop, readErr := exec.StopState(ctx); stop {
	case StopUnknown:
		// Nothing is recorded: the verification stays open and is retried.
		return fmt.Errorf("undo of action %d waits: %w: %w", actionID, ErrStopUnknown, readErr)
	case StopSet:
		_ = recordActionOutcome(ctx, exec.pool, exec.logFn, actionID, "rollback_skipped",
			"emergency stop active; automatic rollback withheld")
		return errors.New("emergency stop withheld verified index rollback")
	}
	identity, err := exec.loadCreatedIndexIdentity(ctx, actionID)
	if err != nil {
		return exec.abandonRevert(ctx, actionID, err.Error())
	}
	current, err := exec.currentIndexIdentity(ctx, identity.Name)
	if err != nil {
		return fmt.Errorf("resolve created index %s: %w", identity.Name, err)
	}
	if current.OID == 0 {
		exec.finishRevert(ctx, actionID, verdict.Reason+"; index already absent")
		return nil
	}
	if current.OID != identity.OID || identity.Shape != "" && current.Shape != identity.Shape {
		return exec.abandonRevert(ctx, actionID,
			"index "+identity.Name+" is no longer the object pg_sage created")
	}
	return exec.dropCreatedIndex(ctx, actionID, identity.Name, verdict)
}

func (e *Executor) dropCreatedIndex(
	ctx context.Context, actionID int64, qualified string, verdict verify.Verdict,
) error {
	dropSQL := "DROP INDEX CONCURRENTLY IF EXISTS " + qualified
	decision, allowed := e.createdIndexRevertDecision(ctx, dropSQL, qualified)
	if !allowed {
		_ = recordActionOutcome(ctx, e.pool, e.logFn, actionID, "rollback_skipped",
			"standing policy withheld automatic rollback")
		return errors.New("standing policy withheld verified index rollback")
	}
	release, err := e.acquireDDLSlot(ctx)
	if err != nil {
		return err
	}
	defer release()
	cfg, _, _ := e.policySnapshot()
	lockOpt := WithLockTimeout(0)
	timeout := time.Minute
	if cfg != nil {
		lockOpt, timeout = WithLockTimeout(cfg.Safety.LockTimeout()), cfg.Safety.DDLTimeout()
	}
	s, err := e.verifiedRecovery(ctx, actionID, decision, dropSQL)
	if err != nil {
		return err
	}
	err = e.recordedIndexRecovery(ctx, s, verdict.Reason, false, func() error {
		return ExecConcurrently(ctx, e.actionDB(), dropSQL, timeout, lockOpt)
	})
	if err != nil {
		return fmt.Errorf("revert verified index action %d: %w", actionID, err)
	}
	e.completeVerificationRevert(ctx, actionID)
	_, _ = value.NewPostgresRepository(e.pool).ZeroCreditOnRevert(ctx, actionID, "rolled_back")
	return nil
}

func (e *Executor) finishRevert(ctx context.Context, actionID int64, reason string) {
	_ = recordActionOutcome(ctx, e.pool, e.logFn, actionID, "rolled_back", reason)
	e.completeVerificationRevert(ctx, actionID)
	_, _ = value.NewPostgresRepository(e.pool).ZeroCreditOnRevert(ctx, actionID, "rolled_back")
}

// revertRefusedPrefix starts the reason of a revert abandoned because the
// index is not provably pg_sage's; an operator retry is refused too.
const revertRefusedPrefix = "revert refused: "

// refusedRevertRetry refuses a retry of a revert abandoned for identity:
// its DROP would hit an object pg_sage did not create (executor-07).
func refusedRevertRetry(outcome, reason string) error {
	if outcome != "rollback_skipped" || !strings.HasPrefix(reason, revertRefusedPrefix) {
		return nil
	}
	return fmt.Errorf("rollback refused: the automatic revert was abandoned (%s); "+
		"check the object and change it by hand", reason)
}

// abandonRevert records a revert that can never be performed safely and
// closes the verification so it is not retried against the wrong object.
func (e *Executor) abandonRevert(ctx context.Context, actionID int64, reason string) error {
	_ = recordActionOutcome(ctx, e.pool, e.logFn, actionID, "rollback_skipped",
		revertRefusedPrefix+reason)
	e.completeVerificationRevert(ctx, actionID)
	return fmt.Errorf("revert of action %d refused: %s", actionID, reason)
}

// resumeIndexVerification resumes due index watches, but only after the
// startup sweep has succeeded: before it, a pre-fix transient unverifiable
// row would replay its revert and drop an index nothing has disproved.
func (e *Executor) resumeIndexVerification(ctx context.Context) {
	if err := e.reopenObservationRetries(ctx); err != nil {
		e.logFn("executor", "index verification resume withheld (indexes kept), "+
			"retried next cycle: %v", err)
		return
	}
	if err := e.indexVerification.ResumeDue(ctx); err != nil {
		e.logFn("executor", "resume index verification: %v", err)
	}
}

// reopenObservationRetries runs at startup, before the first resume, and
// again each cycle until it succeeds: an index watch that a transient read
// error or a shutdown closed before observation retries existed is observed
// again instead of replaying its revert. One past its hard deadline still
// reverts.
func (e *Executor) reopenObservationRetries(ctx context.Context) error {
	if e == nil || e.pool == nil || e.indexVerification == nil || e.retriesReopened.Load() {
		return nil
	}
	sweepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	reopened, err := verify.NewPostgresStateStore(e.pool, 1).ReopenObservationRetries(sweepCtx)
	if err != nil {
		return fmt.Errorf("reopen index verifications closed by a transient error: %w", err)
	}
	e.retriesReopened.Store(true)
	if reopened > 0 {
		e.logFn("executor", "reopened %d index verification(s) closed by a transient "+
			"error; they are observed again", reopened)
	}
	return nil
}

func (e *Executor) configureIndexVerification() {
	if e == nil || e.pool == nil || e.cfg == nil {
		return
	}
	options := verificationOptions(e.cfg)
	store := verify.NewPostgresStateStore(e.pool, options.MinSamples)
	engine, err := verify.NewEngine(
		executorObservationSource{
			ObservationSource: verify.NewPostgresObservationSource(e.pool), executor: e,
		}, store, options,
	)
	if err != nil {
		e.logFn("executor", "index verification unavailable: %v", err)
		return
	}
	if err := engine.EnableV2(e.verificationV2Options()); err != nil {
		e.logFn("executor", "verification v2 unavailable (v1 judges): %v", err)
	}
	verifier := &postgresIndexVerifier{engine: engine, exec: e}
	e.indexVerification = newVerifiedIndexLifecycle(
		verifier, &executorIndexActions{exec: e},
	)
}

func verificationOptions(cfg *config.Config) verify.Options {
	options := verify.DefaultOptions()
	if cfg.Verify.WindowMinutes > 0 {
		options.InitialWindow = time.Duration(cfg.Verify.WindowMinutes) * time.Minute
	}
	if cfg.Verify.WindowMaxMinutes > 0 {
		options.HardMax = time.Duration(cfg.Verify.WindowMaxMinutes) * time.Minute
	}
	if cfg.Verify.MinSamples > 0 {
		options.MinSamples = cfg.Verify.MinSamples
	}
	if cfg.Verify.MinGainPct > 0 {
		options.MinGainPct = cfg.Verify.MinGainPct
	}
	if cfg.Verify.RegressPct > 0 {
		options.RegressPct = cfg.Verify.RegressPct
	}
	if cfg.Verify.WriteImpactPct > 0 {
		options.WriteImpactPct = cfg.Verify.WriteImpactPct
	}
	return withAdmissionOptions(options, cfg)
}

// withAdmissionOptions maps load-admission config. The host CPU ceiling
// is safety.host_cpu_ceiling_pct (cpu_ceiling_pct while unset); the IO
// ceilings are separate keys and never inherit a CPU ceiling. The baseline is
// io_baseline_hours when set, else io_baseline_days as configured: an
// explicit 0 (with no hours) disables the learned baseline.
func withAdmissionOptions(options verify.Options, cfg *config.Config) verify.Options {
	if pct := cfg.Safety.EffectiveHostCPUCeilingPct(); pct > 0 {
		options.CPUCeilingPct = float64(pct)
	}
	if cfg.Safety.DataIOCeilingPct > 0 {
		options.DataIOCeilingPct = float64(cfg.Safety.DataIOCeilingPct)
	}
	if cfg.Safety.WALIOCeilingPct > 0 {
		options.LogIOCeilingPct = float64(cfg.Safety.WALIOCeilingPct)
	}
	options.BaselineDays = cfg.Verify.EffectiveIOBaselineDays()
	return options
}
