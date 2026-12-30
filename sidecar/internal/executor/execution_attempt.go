package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

var (
	ErrExecutedButUnrecorded = errors.New("executed_but_unrecorded")
	ErrIndeterminate         = errors.New("indeterminate")
)

const attemptKey = "execution_attempt_id"

// The unique unresolved key is the durable fence. An interrupted worker can
// never clear another worker's attempt or recycle its claim on lease expiry.
const startAttemptSQL = `/* pg_sage executor */
    INSERT INTO sage.execution_attempt
        (database_name, finding_id, recommendation_id, revision, content_hash,
         decision_id, claim_number, idempotency_key, operation, inverse, pre_state, target_key)
    SELECT COALESCE(NULLIF($1,''), current_database()), $2, NULLIF($3::bigint,0),
           NULLIF($4::int,0), $5, NULLIF($6::bigint,0), NULLIF($7::int,0),
           $8, $9, $10, $11::jsonb, NULLIF($13,'')
      FROM (SELECT id FROM sage.findings WHERE id=$2 AND status='open'
            AND resolved_at IS NULL AND ($12 OR acted_on_at IS NULL)
            AND ($12 OR $3::bigint <> 0 OR recommended_sql=$9)
            FOR SHARE) f
     WHERE CASE WHEN $3::bigint=0 THEN NOT EXISTS (
        SELECT 1 FROM sage.recommendation r
         WHERE r.finding_id=f.id AND r.state IN ('applying','applied','verifying'))
     ELSE EXISTS (
        SELECT 1 FROM sage.recommendation r
         JOIN sage.recommendation_revision v
           ON v.recommendation_id=r.id AND v.revision=r.revision
         WHERE r.id=$3 AND r.finding_id=f.id AND r.state='applying'
           AND r.revision=$4 AND r.approved_hash=$5 AND r.attempt_count=$7
           AND r.lease_until > clock_timestamp() AND v.forward_sql=$9
         FOR SHARE OF r)
     END
    RETURNING id`

func (e *Executor) beginAttempt(
	ctx context.Context, findingID int64, sql, inverse string, state map[string]any,
	decisionID int64, claim *recommendation.Claim,
) (int64, error) {
	if err := e.captureEffectTarget(ctx, sql, state); err != nil {
		return 0, err
	}
	target, _ := state["effect_target"].(effectTarget)
	if err := recordConfigIdentity(ctx, e.pool, sql, state); err != nil {
		return 0, err
	}
	if q, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction); ok {
		state["proposal"] = q.ProposalRef()
		state["precondition_hash"] = q.PreconditionHash
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return 0, fmt.Errorf("encode pre-effect state: %w", err)
	}
	c := recommendation.Claim{
		ContentHash: fmt.Sprintf("%x", sha256.Sum256([]byte(sql+"\x00"+inverse))),
	}
	if claim != nil {
		c = *claim
	}
	var id int64
	// An autocommit insert could outlive a timeout on the finding row.
	// Commit explicitly only after receiving the new attempt ID.
	err = pgx.BeginTxFunc(ctx, e.controlDB(), readCommitted, func(tx pgx.Tx) error {
		if err := boundApprovalLock(ctx, tx); err != nil {
			return err
		}
		column, table := state["validation_column"], state["validation_table"]
		if err := lockAttemptSource(ctx, tx, column, table); err != nil {
			return err
		}
		return tx.QueryRow(ctx, startAttemptSQL, e.databaseName, findingID, c.ID, c.Revision,
			c.ContentHash, decisionID, c.Attempt, attemptIdentity(findingID), sql, inverse, raw,
			exposureActionType(sql) != "", target.key()).Scan(&id)
	})
	if err != nil {
		return 0, attemptStartError(findingID, id, err)
	}
	state[attemptKey] = id
	e.bindValidationAttempt(ctx, id, decisionID, state, raw)
	return id, nil
}

// recordConfigIdentity binds a config change's attempt to the incarnation
// of its target, which its recovery must find unchanged.
func recordConfigIdentity(ctx context.Context, pool *pgxpool.Pool, sql string,
	state map[string]any) error {
	if state["config_change"] == nil {
		return nil
	}
	id, err := configIdentity(ctx, pool, sql)
	if err != nil {
		return err
	}
	state["target_incarnation"] = id
	return nil
}

func attemptStartError(findingID, id int64, err error) error {
	var pgErr *pgconn.PgError
	switch {
	case id > 0:
		return fmt.Errorf("%w: check attempt %d before retry: %w", ErrIndeterminate, id, err)
	case IsLockNotAvailable(err):
		return fmt.Errorf("%w: lock finding %d: %w", ErrLockNotAvailable, findingID, err)
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		return fmt.Errorf("%w: inspect the unresolved attempt for finding %d",
			ErrIndeterminate, findingID)
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("%w: finding %d or its claim changed", ErrFindingNotActionable,
			findingID)
	default:
		return fmt.Errorf("cannot persist attempt before applying finding %d: %w", findingID, err)
	}
}

func attemptIdentity(findingID int64) string {
	return fmt.Sprintf("finding:%d", findingID)
}

func (e *Executor) checkAttempt(ctx context.Context, findingID int) error {
	var blocked bool
	err := e.controlDB().QueryRow(ctx, `/* pg_sage executor */ SELECT EXISTS (
        SELECT 1 FROM sage.execution_attempt
         WHERE database_name=COALESCE(NULLIF($1,''),current_database())
           AND idempotency_key=$2 AND state IN ('indeterminate','executed_but_unrecorded'))`,
		e.databaseName, attemptIdentity(int64(findingID))).Scan(&blocked)
	if err != nil {
		return fmt.Errorf("check interrupted execution: %w", err)
	}
	if blocked {
		return fmt.Errorf("%w: inspect the unresolved attempt for finding %d",
			ErrIndeterminate, findingID)
	}
	return nil
}

// Record the attempt, ledger, finding and recommendation transition atomically.
// A commit with an unknown outcome is never retried by a second insert.
func (e *Executor) recordWithAttempt(
	ctx context.Context, state map[string]any, claim *recommendation.Claim, execErr error,
	insert func(actionLogWriter) (int64, error),
) (int64, error) {
	attempt, ok := state[attemptKey].(int64)
	if !ok {
		return e.recordAction(ctx, claim, execErr, insert)
	}
	if ambiguousExecution(execErr) {
		return 0, fmt.Errorf("%w: inspect attempt %d: %w", ErrIndeterminate, attempt, execErr)
	}
	action, err := e.persistAttempt(ctx, attempt, claim, execErr, insert)
	if err == nil {
		return action, nil
	}
	if execErr != nil {
		return 0, fmt.Errorf("%w: attempt %d: %w", ErrIndeterminate, attempt, err)
	}
	recorded, readErr := e.recordedAction(ctx, attempt)
	if recorded > 0 {
		return recorded, nil
	}
	return 0, e.unrecorded(ctx, attempt, errors.Join(err, readErr))
}

// recordedAction is the action of an attempt already recorded: the record
// transaction committed though its reply was lost. 0 when it is not.
func (e *Executor) recordedAction(ctx context.Context, attempt int64) (int64, error) {
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var action int64
	err := e.controlDB().QueryRow(clean, `/* pg_sage executor */ SELECT COALESCE(action_id, 0)
        FROM sage.execution_attempt WHERE id=$1 AND state='recorded'`, attempt).Scan(&action)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("read settlement of attempt %d: %w", attempt, err)
	}
	return action, nil
}

func settleAttempt(ctx context.Context, tx pgx.Tx, attempt, action int64, execErr error) error {
	if err := checkValidationReceipt(ctx, tx, attempt, execErr); err != nil {
		return err
	}
	status := "recorded"
	if execErr != nil {
		status = "failed"
	}
	var finding int64
	err := tx.QueryRow(ctx, `/* pg_sage executor */ UPDATE sage.execution_attempt
        SET state=$2, action_id=$3, settled_at=clock_timestamp()
        WHERE id=$1 AND state='indeterminate' RETURNING
        CASE WHEN pre_state ? 'exposure_prior' THEN 0 ELSE COALESCE(finding_id,0) END`,
		attempt, status, action).Scan(&finding)
	if err != nil {
		return err
	}
	if execErr != nil {
		if a, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction); ok {
			return failQueuedChange(ctx, tx, a, action, execErr)
		}
		return nil
	}
	if finding == 0 {
		return nil
	}
	_, err = tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.findings
        SET acted_on_at=now(), action_log_id=$1, status='resolved',
            resolved_at=COALESCE(resolved_at,now())
        WHERE id=$2`, action, finding)
	if err != nil {
		return err
	}
	return settleQueuedDecision(ctx, tx, action)
}

func (e *Executor) unrecorded(ctx context.Context, attempt int64, cause error) error {
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	tag, err := e.controlDB().Exec(clean, `/* pg_sage executor */ UPDATE sage.execution_attempt
        SET state='executed_but_unrecorded' WHERE id=$1 AND state='indeterminate'`, attempt)
	if err != nil || tag.RowsAffected() != 1 {
		return fmt.Errorf("%w: verify settlement for attempt %d: %w",
			ErrIndeterminate, attempt, errors.Join(cause, err))
	}
	return fmt.Errorf("%w: reconcile attempt %d before retry: %w",
		ErrExecutedButUnrecorded, attempt, cause)
}

func ambiguousExecution(err error) bool {
	var network net.Error
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Severity == "FATAL" || pgErr.Severity == "PANIC" ||
			strings.HasPrefix(pgErr.Code, "08") || pgErr.Code == "40003"
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &network) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled)
}

// AmbiguousStatus is the public, non-retryable status for a lost response.
func AmbiguousStatus(err error) string {
	switch {
	case errors.Is(err, ErrExecutedButUnrecorded):
		return "executed_but_unrecorded"
	case errors.Is(err, ErrIndeterminate):
		return "indeterminate"
	}
	return ""
}

func needsReconciliation(err error) bool {
	return AmbiguousStatus(err) != ""
}
