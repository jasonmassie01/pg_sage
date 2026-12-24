package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/recommendation"
)

// Bound each admission phase independently. Queue locks, the claim, and the
// pre-effect fence are transactional even when the eventual DDL is top level.
// Neither the operation nor its durable settlement may inherit this deadline.
func (e *Executor) approvalStage(ctx context.Context, d ActionPolicyDecision) (
	context.Context, context.CancelFunc) {
	safety := config.DefaultLockTimeoutMs
	if cfg, _, _ := e.policySnapshot(); cfg != nil {
		safety = cfg.Safety.LockTimeout()
	}
	ms := policy.EffectiveLockTimeoutMS(d.LockCeilingMS, int64(safety))
	ms = min(ms, preflightReadTimeout.Milliseconds())
	return context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
}

// pg_stat_statements can be expensive on a busy server. A best-effort health
// scan cannot consume the budget of a mandatory authorization check.
func (e *Executor) approvalSnapshot(ctx context.Context, d ActionPolicyDecision,
	ids []int64) map[string]any {
	read, cancel := e.approvalStage(ctx, d)
	defer cancel()
	before := e.snapshotBeforeState(read, ids)
	if read.Err() == context.DeadlineExceeded {
		before["health_snapshot_timed_out"] = true
	}
	return before
}

// Before starting any SQL, persist the attempt while rechecking the finding
// and its claim. A blocked FOR SHARE must not look like the operation ran.
func (e *Executor) startApprovedAttempt(ctx context.Context, id int64, sql, inverse string,
	before map[string]any, d ActionPolicyDecision, claim *recommendation.Claim) error {
	begin, cancel := e.approvalStage(ctx, d)
	defer cancel()
	if err := checkPlanPreflight(begin, before); err != nil {
		return err
	}
	if id == 0 {
		if err := e.captureEffectTarget(begin, sql, before); err != nil {
			return err
		}
		if err := recordConfigIdentity(begin, e.pool, sql, before); err != nil {
			return err
		}
		_, err := e.beginEffect(begin, specialistEffect{kind: "policy", decision: d.DecisionID,
			operation: sql, inverse: inverse, before: before})
		return err
	}
	_, err := e.beginAttempt(begin, id, sql, inverse, before, d.DecisionID, claim)
	if err != nil && begin.Err() != nil {
		return fmt.Errorf("preflight for finding %d: %w", id, errors.Join(err, begin.Err()))
	}
	return err
}

// Client cancellation alone can leave PostgreSQL waiting on FOR SHARE or
// FOR UPDATE after the client has returned. Set a transaction-local bound
// on the server as well, never rounding a positive budget down to zero.
func boundApprovalLock(ctx context.Context, tx pgx.Tx) error {
	wait := preflightReadTimeout
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline))
	}
	if wait <= 0 {
		return context.DeadlineExceeded
	}
	ms := fmt.Sprintf("%dms", max(int64(1), wait.Milliseconds()))
	_, err := tx.Exec(ctx,
		`/* pg_sage executor */ SELECT pg_catalog.set_config('lock_timeout',$1,true)`, ms)
	if err != nil {
		return fmt.Errorf("bound approval lock wait: %w", err)
	}
	return nil
}
