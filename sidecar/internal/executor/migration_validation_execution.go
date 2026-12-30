package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/migration/validation"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/store"
)

// IsValidationProposal identifies the review subtype. SQL alone cannot distinguish
// a NOT NULL constraint from a foreign key or a CHECK with the same name.
func IsValidationProposal(a store.QueuedAction) bool {
	return a.ActionType == "alter_table" && a.ActionRisk == "high" && a.RollbackSQL == "" &&
		len(a.PreconditionHash) == 64 && a.IdentityKey == validationKind+":"+a.PreconditionHash
}

func queuedValidation(ctx context.Context) (store.QueuedAction, bool) {
	a, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	return a, ok && strings.HasPrefix(a.IdentityKey, validationKind+":")
}

func (e *Executor) checkValidationFinding(ctx context.Context, id int, sql, undo string,
	f manualFinding) error {
	a, marked := queuedValidation(ctx)
	detail := detailMap(f.detail)
	if !marked && !requiresValidation(f.category, detail, sql) {
		return nil
	}
	if !marked || !store.OwnsChange(ctx) || !IsValidationProposal(a) || !e.validationProvider() ||
		f.category != validationKind || undo != "" || a.FindingID != id || a.ProposedSQL != sql ||
		a.PolicyDecision != PolicyDecisionQueueApproval || a.ProposedVia != "" ||
		a.PrincipalID != "" || !strings.HasPrefix(a.ProposedBy, "user:") || a.DecidedAt == nil ||
		a.ProposalRef().Kind != "finding" || (a.DatabaseID == nil) != (e.databaseID == nil) ||
		(a.DatabaseID != nil && *a.DatabaseID != *e.databaseID) {
		return ErrValidationUnavailable
	}
	t, ok := validation.Parse(sql)
	request, _ := detail["validation_request"].(map[string]any)
	if !ok || t.SQL() != sql || !validValidationTarget(t) || detail["source"] != validationSource ||
		detail["table"] != t.Relation() || detail["proof"] != a.PreconditionHash ||
		request["digest"] != validationRequest(a).Digest ||
		f.ident != t.Relation()+"|"+a.PreconditionHash {
		return ErrValidationChanged
	}
	return nil
}

// The same check binds attempt publication, DDL and the two receipt outcomes.
func lockAttemptSource(ctx context.Context, tx pgx.Tx, column, table any) error {
	if err := lockQueuedEffect(ctx, tx); err != nil {
		return err
	}
	a, ok := queuedValidation(ctx)
	if !ok {
		return nil
	}
	if !IsValidationProposal(a) || !store.OwnsChange(ctx) {
		return ErrValidationChanged
	}
	var id int
	err := tx.QueryRow(ctx, `/* pg_sage executor */ SELECT f.id
		FROM sage.findings f JOIN sage.action_queue q ON q.finding_id=f.id
		WHERE q.id=$1 AND q.worker=$2 AND q.holds_change_slot AND f.category=$3
			AND f.detail->>'proof'=$4 AND f.detail->>'source'=$5 AND f.detail->>'column'=$6
			AND f.detail->>'table'=$7 AND f.object_identifier=$7||'|'||$4 AND f.rollback_sql IS NULL
			AND f.detail->'validation_request'=$8::jsonb AND f.status='open'
			AND f.detail->'approval_required'='true'::jsonb
			AND f.acted_on_at IS NULL AND f.resolved_at IS NULL AND f.action_log_id IS NULL
			AND f.object_type='table' AND f.recommended_sql=q.proposed_sql
			AND q.decided_at=$9 AND q.action_log_id IS NULL
			AND (q.cooldown_until IS NULL OR q.cooldown_until<=clock_timestamp())
		FOR SHARE OF f`, a.ID, store.ChangeOwner(ctx), validationKind, a.PreconditionHash,
		validationSource, column, table, validationRequest(a), a.DecidedAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrValidationChanged
	}
	return err
}

func captureValidation(ctx context.Context, q catalogread.Querier, a store.QueuedAction,
	before map[string]any) error {
	t, ok := validation.Parse(a.ProposedSQL)
	if !ok || !IsValidationProposal(a) || t.SQL() != a.ProposedSQL {
		return ErrValidationChanged
	}
	p, err := validation.Inspect(ctx, q, t)
	if err != nil {
		return fmt.Errorf("read approved validation evidence: %w", err)
	}
	if !p.Pending() || p.Digest() != a.PreconditionHash {
		return ErrValidationChanged
	}
	before["effect_target"] = effectTarget{Kind: validationKind, Object: t.SQL(), Present: true,
		DatabaseOID: p.Database, TableOID: p.RelationOID, ObjectOID: p.ConstraintOID,
		ObjectShape: p.Digest()}
	before["validation_column"], before["validation_table"] = p.Column, t.Relation()
	before["validation_attnum"], before["validation_type"] = p.Number, p.Type
	before["validation_worker"] = store.ChangeOwner(ctx)
	before["validation_bytes"], before["recovery_limit"] = p.Bytes, "forward_fix_only"
	return nil
}

type validationScan struct {
	target    validation.Target
	digest    string
	limit     time.Duration
	before    validation.Proof
	attempted bool
	scanning  bool
	verified  bool
}

func (e *Executor) validationScan(a store.QueuedAction, d ActionPolicyDecision) (
	*validationScan, error) {
	t, ok := validation.Parse(a.ProposedSQL)
	if !ok || !IsValidationProposal(a) || !e.validationProvider() || t.SQL() != a.ProposedSQL {
		return nil, ErrValidationUnavailable
	}
	limit := e.validationBudget(a.ProposedSQL, d)
	if limit < time.Millisecond {
		return nil, ErrValidationUnavailable
	}
	return &validationScan{target: t, digest: a.PreconditionHash, limit: limit}, nil
}

func (e *Executor) validationBudget(sql string, d ActionPolicyDecision) time.Duration {
	lock := time.Duration(e.lockTimeoutMS(sql, d)) * time.Millisecond
	return min(validationLimit, lock, e.ddlTimeoutFor(sql))
}

func (e *Executor) currentValidationPolicy(ctx context.Context, sql string) (
	ActionPolicyDecision, error) {
	d := e.explainOperatorAction(ctx, sql)
	switch d.BlockedReason {
	case string(policy.ReasonEmergencyStop):
		return d, ErrEmergencyStop
	case string(policy.ReasonStopUnknown):
		return d, ErrStopUnknown
	}
	if !e.validationProvider() || d.Decision != PolicyDecisionExecute {
		return d, ErrValidationUnavailable
	}
	return d, nil
}

func (r *validationScan) guard(o *ddlOpts) {
	o.validation = true
	o.before, o.after = r.lock, r.confirm
}

// Set all three bounds in the first statement. Keep tighter server settings.
// PostgreSQL 18 and 19 express each of these pg_settings values in milliseconds.
func setValidationTimeouts(ctx context.Context, tx pooledExecutor,
	timeout time.Duration, lockMS int) error {
	tag, err := tx.Exec(ctx, `SELECT pg_catalog.set_config(name,
		LEAST(NULLIF(setting::bigint,0),$1::bigint,NULLIF($2::bigint,0))::text,true)
		FROM pg_catalog.pg_settings
		WHERE name IN ('transaction_timeout','statement_timeout','lock_timeout')`,
		timeout.Milliseconds(), lockMS)
	if err != nil {
		return fmt.Errorf("bound validation transaction: %w", err)
	}
	if tag.RowsAffected() != 3 {
		return ErrValidationUnavailable
	}
	return nil
}

func (r *validationScan) lock(ctx context.Context, tx pgx.Tx) error {
	lock := "LOCK TABLE ONLY " + r.target.Relation() + " IN SHARE UPDATE EXCLUSIVE MODE NOWAIT"
	if _, err := tx.Exec(ctx, lock); err != nil {
		return wrapDDLError(err)
	}
	p, err := validation.Inspect(ctx, tx, r.target)
	if err != nil {
		return fmt.Errorf("inspect locked validation target: %w", err)
	}
	if !p.Pending() || p.Digest() != r.digest {
		return ErrValidationChanged
	}
	r.before = p
	return r.checkWaiters(ctx, tx)
}

func (r *validationScan) checkWaiters(ctx context.Context, tx pgx.Tx) error {
	var held, waiting bool
	err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE pid=pg_catalog.pg_backend_pid()
		AND mode='ShareUpdateExclusiveLock' AND granted)>0, count(*) FILTER (WHERE NOT granted)>0
		FROM pg_catalog.pg_locks WHERE database=$1 AND relation=$2 AND locktype='relation'`,
		r.before.Database, r.before.RelationOID).Scan(&held, &waiting)
	if err != nil {
		return fmt.Errorf("check validation lock queue: %w", err)
	}
	if !held {
		return ErrValidationChanged
	}
	if waiting {
		return ErrLockNotAvailable
	}
	return nil
}

func (r *validationScan) confirm(ctx context.Context, tx pgx.Tx) error {
	p, err := validation.Inspect(ctx, tx, r.target)
	if err != nil {
		return fmt.Errorf("verify NOT NULL in the validation transaction: %w", err)
	}
	if !p.VerifiedFrom(r.before) {
		return ErrValidationChanged
	}
	return r.checkWaiters(ctx, tx)
}

type validationReceipt struct {
	State      string `json:"state"`
	Attempted  bool   `json:"attempted"`
	LimitMS    int64  `json:"limit_ms,omitempty"`
	ElapsedUS  int64  `json:"elapsed_us,omitempty"`
	Constraint uint32 `json:"constraint_oid,omitempty"`
	Table      uint32 `json:"table_oid,omitempty"`
}

func (e *Executor) executeValidation(ctx context.Context, a store.QueuedAction,
	before map[string]any, d ActionPolicyDecision) error {
	w, _ := before[witnessKey].(*validationWitness)
	if w == nil || w.Decision != d.DecisionID || w.Attempt != before[attemptKey] {
		return ErrValidationChanged
	}
	if err := e.checkFreeConnections(ctx); err != nil {
		return err
	}
	current, err := e.currentValidationPolicy(ctx, a.ProposedSQL)
	if err != nil {
		return err
	}
	run, err := e.validationScan(a, d)
	if err != nil {
		return err
	}
	run.limit = min(run.limit, e.validationBudget(a.ProposedSQL, current))
	if run.limit < time.Millisecond {
		return ErrValidationUnavailable
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, run.limit)
	defer cancel()
	err = ExecInTransaction(ctx, e.actionDB(), run.target.SQL(), run.limit,
		e.lockOption(a.ProposedSQL, d), run.authorized(e, w))
	state, err := run.result(err)
	before["validation_receipt"] = validationReceipt{State: state, Attempted: run.attempted,
		Constraint: run.before.ConstraintOID, Table: run.before.RelationOID,
		LimitMS: run.limit.Milliseconds(), ElapsedUS: time.Since(start).Microseconds()}
	return err
}

func (r *validationScan) result(err error) (string, error) {
	var pgErr *pgconn.PgError
	server := errors.As(err, &pgErr)
	switch {
	case err == nil && r.verified:
		return "validated", nil
	case r.verified && (errors.Is(err, pgx.ErrTxCommitRollback) ||
		(server && !ambiguousExecution(err))):
		return "failed", errors.New("validation did not commit, check the migration again")
	case err == nil || r.verified:
		return "unknown", ErrIndeterminate
	case errors.Is(err, ErrValidationChanged):
		return "changed", err
	case errors.Is(err, ErrEmergencyStop):
		return "stopped", ErrEmergencyStop
	case errors.Is(err, ErrLockNotAvailable):
		return "busy", fmt.Errorf("%w, review again when the table is quiet", ErrLockNotAvailable)
	case server && pgErr.Code == "23502" && r.scanning && pgErr.Where == "" &&
		pgErr.SchemaName == r.target.Schema && pgErr.TableName == r.target.Table &&
		pgErr.ColumnName != "" && pgErr.ColumnName == r.before.Column:
		return "nulls", errValidationNulls
	case errors.Is(err, context.DeadlineExceeded) || (server && pgErr.Code == "25P04") ||
		(server && pgErr.Code == "57014" && strings.Contains(pgErr.Message, "statement timeout")):
		return "timeout", errValidationTimeout
	case server && !ambiguousExecution(err):
		return "failed", errors.New(store.ChangeFailureReason(err))
	default:
		return "failed", err
	}
}

var (
	errValidationNulls = errors.New("Existing NULL values were left unchanged, so ask the " +
		"data owner for the correct values before reviewing again.")
	errValidationTimeout = errors.New("Validation ran out of time. Review again at lower load.")
)

// Keep the existing failure, cooldown and ownership rules. Changes can show only a
// fixed sentence, never a server detail containing a candidate row or other data.
func failQueuedChange(ctx context.Context, tx pgx.Tx, a store.QueuedAction, id int64,
	cause error) error {
	err := store.FailChangeTx(ctx, tx, a.ID, id, fmt.Errorf("executing SQL: %w", cause))
	if err != nil || !IsValidationProposal(a) {
		return err
	}
	var code, detail string
	switch {
	case errors.Is(cause, errValidationNulls):
		code, detail = "validation_nulls", errValidationNulls.Error()
	case errors.Is(cause, ErrLockNotAvailable):
		code = "validation_busy"
		detail = "The table is busy. Check blocking sessions and review again when it is quiet."
	case errors.Is(cause, errValidationTimeout):
		code, detail = "validation_timeout", errValidationTimeout.Error()
	case errors.Is(cause, ErrValidationChanged):
		code, detail = "validation_changed", ErrValidationChanged.Error()
	case errors.Is(cause, ErrEmergencyStop), errors.Is(cause, ErrStopUnknown):
		code = "validation_stopped"
		detail = "Validation stopped. Check the stop switch with the operator before a new review."
	case errors.Is(cause, ErrNoConnections):
		code = "validation_held"
		detail = "Validation could not start. Check free connections before a new review."
	case errors.Is(cause, ErrValidationUnavailable):
		code = "validation_held"
		detail = "Validation was withheld. Review the database and policy before trying again."
	default:
		return nil
	}
	tag, err := tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.action_queue
		SET failure_code=$3, failure_detail=$4
		WHERE id=$1 AND action_log_id=$2 AND status='failed'`, a.ID, id, code, detail)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("validation receipt %d was not recorded", id)
	}
	return err
}
