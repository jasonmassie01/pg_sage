package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/backendguard"
)

type changeOwnerKey struct{}

var ErrOtherChange = errors.New("another change is running")

// WithChangeOwner binds a fresh claim to the same transaction as the yes.
// Callers must retain this context until the result is durably recorded.
func WithChangeOwner(ctx context.Context) context.Context {
	return context.WithValue(ctx, changeOwnerKey{}, uuid.NewString())
}

// ChangeGrace permits six missed heartbeats before inspecting a watched backend.
const ChangeGrace = 90 * time.Second

// Running workers outlive HTTP requests, and can outlive their database
// runtime while it drains. Their UUID stays reserved even on missed writes.
var runningChanges sync.Map

func KeepChangeActive(ctx context.Context) func() {
	owner := ChangeOwner(ctx)
	if owner == "" {
		return func() {}
	}
	runningChanges.Store(owner, struct{}{})
	return func() { runningChanges.Delete(owner) }
}

func ChangeOwner(ctx context.Context) string {
	owner, _ := ctx.Value(changeOwnerKey{}).(string)
	return owner
}

// OwnsChange reports whether a queue worker is responsible for settlement.
func OwnsChange(ctx context.Context) bool {
	return ChangeOwner(ctx) != ""
}

func claimChange(ctx context.Context, tx pgx.Tx, a QueuedAction) error {
	id := a.ID
	_, _, signal := backendguard.ParseSignal(a.ProposedSQL)
	owner, _ := ctx.Value(changeOwnerKey{}).(string)
	if owner == "" {
		return nil
	}
	tag, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
 SET worker=$2, holds_change_slot=$3, started_at=clock_timestamp(), heartbeat_at=clock_timestamp()
 WHERE id=$1 AND status='approved' AND worker=''`, id, owner, !signal)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" &&
		pgErr.ConstraintName == "action_queue_one_running" {
		return ErrOtherChange
	}
	if err != nil {
		return fmt.Errorf("claim approved change %d: %w", id, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("change %d lost its approval", id)
	}
	return nil
}

// Heartbeat never renews a different worker or changes authorization.
func (s *ActionStore) ChangeHeartbeat(ctx context.Context, id int) error {
	owner, _ := ctx.Value(changeOwnerKey{}).(string)
	if owner == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
 SET heartbeat_at=clock_timestamp() WHERE id=$1 AND worker=$2 AND status='approved'`, id, owner)
	return err
}

type ChangeProgress struct {
	VerifiedNotNull                           bool
	Outcome, Verdict                          string
	Status, Title, Code, Detail, Verification string
	Started, Finished                         *time.Time
	ActionID                                  *int64
}

// Keep SQL and raw error text out of the progress resource.
func (s *ActionStore) Change(ctx context.Context, id int) (ChangeProgress, error) {
	var c ChangeProgress
	err := s.pool.QueryRow(ctx,
		`/* pg_sage */ SELECT q.status,COALESCE(f.title,q.action_type,'Change'),
 q.failure_code,q.failure_detail,COALESCE(q.verification_status,''),q.started_at,
 CASE WHEN q.status NOT IN ('approved','pending','scheduled')
   THEN COALESCE(q.last_attempt_at,q.decided_at) END, q.action_log_id,
 COALESCE(l.outcome,''),COALESCE(o.verdict,''),
 CASE WHEN l.action_type='validate_not_null' AND q.status='executed'
      AND q.verification_status='verified' AND l.outcome='success'
      AND l.finding_id=q.finding_id AND l.sql_executed=q.proposed_sql
      AND l.before_state->>'precondition_hash'=q.precondition_hash
      AND l.after_state->'validation'->>'state'='validated'
  THEN EXISTS (SELECT FROM sage.execution_attempt x
    CROSS JOIN LATERAL (SELECT x.pre_state->'validation_commit' AS proof) c
    WHERE x.action_id=l.id AND x.decision_id=l.decision_id AND x.state='recorded'
     AND x.finding_id=q.finding_id AND x.operation=q.proposed_sql
     AND x.pre_state->>'precondition_hash'=q.precondition_hash
     AND c.proof->>'proof'=q.precondition_hash AND c.proof->>'worker'=q.worker
     AND c.proof->>'queue_id'=q.id::text AND c.proof->>'attempt_id'=x.id::text
     AND c.proof->>'decision_id'=l.decision_id::text
     AND c.proof->>'table_oid'=l.after_state->'validation'->>'table_oid'
     AND c.proof->>'constraint_oid'=l.after_state->'validation'->>'constraint_oid')
  ELSE false END
 FROM sage.action_queue q LEFT JOIN sage.findings f ON f.id=q.finding_id
 LEFT JOIN sage.action_log l ON l.id=q.action_log_id
 LEFT JOIN sage.action_outcome o ON o.action_log_id=l.id WHERE q.id=$1`, id).
		Scan(&c.Status, &c.Title, &c.Code, &c.Detail, &c.Verification,
			&c.Started, &c.Finished, &c.ActionID, &c.Outcome, &c.Verdict, &c.VerifiedNotNull)
	return c, err
}

// Record a definite statement failure alongside its action and attempt. If a
// reply is lost, the worker must observe this row before attempting any write.
func FailChangeTx(ctx context.Context, tx pgx.Tx, id int, logID int64, cause error) error {
	owner, _ := ctx.Value(changeOwnerKey{}).(string)
	if owner == "" {
		return nil
	}
	code, detail := changeFailure(cause)
	tag, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
 SET status='failed', holds_change_slot=false, action_log_id=$3, failure_code=$4, failure_detail=$5,
 last_attempt_at=clock_timestamp(), attempt_count=attempt_count+1, verification_status='failed',
 cooldown_until=now()+interval '1 hour',reason=$7,
 last_failure_fingerprint=failure_fingerprint, failure_fingerprint=$6
 WHERE id=$1 AND worker=$2 AND status='approved'`,
		id, owner, logID, code, detail, failureFingerprint(cause.Error()),
		ChangeFailureReason(cause))
	if err != nil {
		return fmt.Errorf("record failed change %d: %w", id, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("lost ownership of change %d", id)
	}
	return nil
}

// ChangeFailureReason keeps a decision and its queue receipt consistent.
// Never pass through a database server's raw error, hint or detail.
func ChangeFailureReason(err error) string {
	if err == nil {
		return ""
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		_, detail := changeFailure(err)
		return detail
	}
	return err.Error()
}

var ErrInterruptedIndex = errors.New("pg_sage restarted before the index build finished")

func changeFailure(err error) (string, string) {
	if errors.Is(err, ErrInterruptedIndex) {
		return "restarted", "The index build was interrupted. Check the recorded cleanup before retrying."
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "42501":
			return "no_access", "PostgreSQL refused permission (42501). Check the action role."
		case "55P03":
			return "lock_timeout", "PostgreSQL lock timeout (SQLSTATE 55P03). Check blocking sessions."
		case "57014":
			return "cancelled", "PostgreSQL cancelled the statement (57014)."
		}
	}
	return "failed", "The change failed. Inspect its execution history before retrying."
}

// CompleteChange is the fallback for a typed runner, a refusal before the
// statement, or an ambiguous reply. A regular statement commits its own result
// with its attempt, so the acknowledgement is read-only in that case.
func (s *ActionStore) CompleteChange(ctx context.Context, id int, logID int64, verification,
	uncertain string, cause error) error {
	owner, _ := ctx.Value(changeOwnerKey{}).(string)
	if owner == "" {
		return fmt.Errorf("queue item %d has no execution owner", id)
	}
	if verification == "" {
		verification = "pending"
	}
	status, code, detail, fp := "executed", "", "", ""
	switch {
	case uncertain == "indeterminate" || uncertain == "executed_but_unrecorded":
		status, verification, code = uncertain, uncertain, uncertain
		detail = "Inspect the recorded attempt and the target before retrying."
	case cause != nil:
		status, verification = "failed", "failed"
		code, detail = changeFailure(cause)
		fp = failureFingerprint(cause.Error())
	case logID <= 0:
		return fmt.Errorf("queue item %d has no recorded action", id)
	}
	reason := detail
	if status == "failed" {
		reason = ChangeFailureReason(cause)
	}
	tag, err := s.pool.Exec(ctx, finishChangeSQL, id, owner, status, logID, verification,
		code, detail, fp, reason)
	if err != nil {
		return fmt.Errorf("record change %d: %w", id, err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var matches bool
	err = s.pool.QueryRow(ctx, `/* pg_sage */ SELECT status=$3 AND
 ($3<>'executed' OR action_log_id=$4) FROM sage.action_queue WHERE id=$1 AND worker=$2`,
		id, owner, status, logID).Scan(&matches)
	if err != nil {
		return fmt.Errorf("read change %d settlement: %w", id, err)
	}
	if !matches {
		return fmt.Errorf("another result was recorded for change %d", id)
	}
	return nil
}

const finishChangeSQL = `/* pg_sage */ UPDATE sage.action_queue
 SET status=$3, holds_change_slot=false, action_log_id=NULLIF($4::bigint,0),
     verification_status=$5,
     last_attempt_at=clock_timestamp(), attempt_count=attempt_count+1,
     failure_code=$6, failure_detail=$7, reason=COALESCE(NULLIF($9,''),reason),
     cooldown_until=CASE WHEN $3='failed' THEN now()+interval '1 hour' END,
     last_failure_fingerprint=failure_fingerprint, failure_fingerprint=NULLIF($8,'')
 WHERE id=$1 AND worker=$2 AND status='approved'`

// ReclaimChange compares both the observed worker and heartbeat so only one reconciler wins.
func (s *ActionStore) ReclaimChange(ctx context.Context, id int, beat time.Time,
	previous string) (bool, error) {
	owner, _ := ctx.Value(changeOwnerKey{}).(string)
	if owner == "" || previous == "" || owner == previous {
		return false, errors.New("missing or unchanged reconciliation owner")
	}
	if _, active := runningChanges.Load(previous); active {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
 SET worker=$3,heartbeat_at=clock_timestamp()
 WHERE id=$1 AND status='approved' AND worker=$4 AND heartbeat_at=$2
 AND heartbeat_at<clock_timestamp()-$5::interval`, id, beat, owner, previous, ChangeGrace)
	return tag.RowsAffected() == 1, err
}
