package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/store"
)

// Only the exported fields become the validation_commit proof. The original
// attempt image stays in memory for exact comparisons before DDL and settlement.
type validationWitness struct {
	Attempt    int64  `json:"attempt_id"`
	Decision   int64  `json:"decision_id"`
	Queue      int    `json:"queue_id"`
	Worker     string `json:"worker"`
	Proof      string `json:"proof"`
	Constraint uint32 `json:"constraint_oid"`
	Table      uint32 `json:"table_oid"`

	pre                        []byte
	database, column, relation string
	pid                        int32
	key                        int64
}

const witnessKey = "validation_witness"

func (e *Executor) bindValidationAttempt(ctx context.Context, id, decision int64,
	state map[string]any, raw []byte) {
	a, ok := queuedValidation(ctx)
	if !ok {
		return
	}
	target, _ := state["effect_target"].(effectTarget)
	column, _ := state["validation_column"].(string)
	relation, _ := state["validation_table"].(string)
	state[witnessKey] = &validationWitness{
		Attempt: id, Decision: decision, Queue: a.ID, Worker: store.ChangeOwner(ctx),
		Proof: a.PreconditionHash, Constraint: target.ObjectOID, Table: target.TableOID,
		pre: raw, database: e.databaseName, column: column, relation: relation,
	}
}

func (w *validationWitness) lock(ctx context.Context, tx pgx.Tx, committed bool) error {
	a, ok := queuedValidation(ctx)
	if !ok || w == nil || w.Attempt <= 0 || w.Decision <= 0 || w.Queue != a.ID ||
		w.Worker == "" || w.Worker != store.ChangeOwner(ctx) || w.Proof != a.PreconditionHash {
		return ErrValidationChanged
	}
	if err := lockAttemptSource(ctx, tx, w.column, w.relation); err != nil {
		return err
	}
	var expected any
	if committed {
		expected = w
	}
	var id int64
	err := tx.QueryRow(ctx, `/* pg_sage executor */ SELECT id FROM sage.execution_attempt
		WHERE id=$1 AND state='indeterminate' AND action_id IS NULL AND finding_id=$2
		AND decision_id=$3 AND operation=$4 AND inverse='' AND target_key=$5
		AND database_name=COALESCE(NULLIF($6,''),current_database())
		AND idempotency_key=$7 AND pre_state-'validation_commit'=$8::jsonb
		AND pre_state->'validation_commit' IS NOT DISTINCT FROM $9::jsonb
		FOR UPDATE`, w.Attempt, a.FindingID, w.Decision, a.ProposedSQL,
		validationKind+":"+a.ProposedSQL, w.database, attemptIdentity(int64(a.FindingID)),
		w.pre, expected).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrValidationChanged
	}
	if err != nil {
		return fmt.Errorf("confirm validation attempt: %w", err)
	}
	return nil
}

// The same catalog, worker and attempt can be present on two writable physical
// copies. A transaction-local lock on a fresh key cannot have been copied.
func (w *validationWitness) start(ctx context.Context, tx pgx.Tx) error {
	var held bool
	err := tx.QueryRow(ctx, `/* pg_sage executor */ WITH fresh AS MATERIALIZED (
		SELECT pg_catalog.hashtextextended(pg_catalog.gen_random_uuid()::text,$1) AS k)
		SELECT k, pg_catalog.pg_backend_pid(), pg_catalog.pg_try_advisory_xact_lock(k)
		FROM fresh`, w.Attempt).Scan(&w.key, &w.pid, &held)
	if err != nil {
		return fmt.Errorf("bind validation connection: %w", err)
	}
	if !held {
		return ErrValidationUnavailable
	}
	return nil
}

func (w *validationWitness) visible(ctx context.Context, e *Executor) error {
	var seen bool
	err := e.controlDB().QueryRow(ctx, `/* pg_sage executor */ SELECT EXISTS (
		SELECT FROM pg_catalog.pg_locks
		WHERE locktype='advisory' AND granted AND pid=$1 AND objsubid=1
		AND database=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
		AND classid::bigint=(($2::bigint >> 32) & 4294967295)
		AND objid::bigint=($2::bigint & 4294967295))`, w.pid, w.key).Scan(&seen)
	if err != nil {
		return fmt.Errorf("confirm validation connection: %w", err)
	}
	if !seen {
		return ErrValidationUnavailable
	}
	return nil
}

func (r *validationScan) authorized(e *Executor, w *validationWitness) DDLOption {
	return func(o *ddlOpts) {
		r.guard(o)
		before, after := o.before, o.after
		o.before = func(ctx context.Context, tx pgx.Tx) error {
			if err := w.start(ctx, tx); err != nil {
				return err
			}
			if err := before(ctx, tx); err != nil {
				return err
			}
			if err := r.recheck(ctx, tx, e, w, false); err != nil {
				return err
			}
			r.attempted, r.scanning = true, true
			return nil
		}
		o.after = func(ctx context.Context, tx pgx.Tx) error {
			r.scanning = false
			if err := after(ctx, tx); err != nil {
				return err
			}
			if err := w.mark(ctx, tx); err != nil {
				return err
			}
			if err := r.recheck(ctx, tx, e, w, true); err != nil {
				return err
			}
			r.verified = true
			return nil
		}
	}
}

func (r *validationScan) recheck(ctx context.Context, tx pgx.Tx, e *Executor,
	w *validationWitness, marked bool) error {
	if r.before.ConstraintOID != w.Constraint || r.before.RelationOID != w.Table {
		return ErrValidationChanged
	}
	if err := w.visible(ctx, e); err != nil {
		return err
	}
	if err := w.lock(ctx, tx, marked); err != nil {
		return err
	}
	d, err := e.currentValidationPolicy(ctx, r.target.SQL())
	if err != nil {
		return err
	}
	if e.validationBudget(r.target.SQL(), d) < r.limit {
		return ErrValidationUnavailable
	}
	switch state, _ := e.StopState(ctx); state {
	case StopSet:
		return ErrEmergencyStop
	case StopUnknown:
		return ErrStopUnknown
	}
	if err := r.checkWaiters(ctx, tx); err != nil {
		return err
	}
	if run := runFromContext(ctx); run != nil {
		if cause := run.halt(); cause != nil {
			return &StoppedError{Cause: cause}
		}
	}
	a, _ := queuedValidation(ctx)
	return decisionCurrent(a, a.DecidedBy, time.Now())
}

// Persist proof on the acting connection, in the same transaction as VALIDATE.
// No marker can survive a rollback. It is never sufficient for success credit.
func (w *validationWitness) mark(ctx context.Context, tx pgx.Tx) error {
	tag, err := tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.execution_attempt
		SET pre_state=jsonb_set(pre_state,'{validation_commit}',$2::jsonb)
		WHERE id=$1 AND state='indeterminate' AND pre_state=$3::jsonb`,
		w.Attempt, w, w.pre)
	if err != nil {
		return fmt.Errorf("record validation commit: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrValidationChanged
	}
	return nil
}

type validationReceiptKey struct{}

func validationReceiptContext(ctx context.Context, before map[string]any, sql string) (
	context.Context, *time.Time, string) {
	a, ok := queuedValidation(ctx)
	if !ok {
		return ctx, nil, sql
	}
	// The intended operation lives on the attempt. The log must distinguish a
	// refused precondition from an actual scan that PostgreSQL rolled back.
	check, _ := before["validation_receipt"].(validationReceipt)
	if !check.Attempted {
		sql = ""
	}
	w, _ := before[witnessKey].(*validationWitness)
	delete(before, witnessKey)
	return context.WithValue(ctx, validationReceiptKey{}, w), a.DecidedAt, sql
}

func checkValidationReceipt(ctx context.Context, tx pgx.Tx, id int64, cause error) error {
	if _, ok := queuedValidation(ctx); !ok {
		return nil
	}
	w, _ := ctx.Value(validationReceiptKey{}).(*validationWitness)
	if w == nil || w.Attempt != id {
		return ErrValidationChanged
	}
	return w.lock(ctx, tx, cause == nil)
}
