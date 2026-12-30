package executor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/migration/validation"
	"github.com/pg-sage/sidecar/internal/store"
)

const (
	validationKind   = "validate_not_null"
	validationSource = "migration_validation"
	validationLimit  = 1200 * time.Millisecond
)

var (
	ErrValidationChanged     = errors.New("the validation target changed, check the migration again")
	ErrValidationUnavailable = errors.New("validation is unavailable, review the migration and policy")
)

// ProposeValidation creates a question, never a decision or a DDL statement to run now.
// The client supplies a review digest. Only the parsed, server-checked target supplies SQL.
func (e *Executor) ProposeValidation(ctx context.Context, sql, digest string,
	userID int) (int, error) {
	if _, err := e.approvalQueue(); err != nil || userID <= 0 || !e.validationProvider() {
		return 0, ErrValidationUnavailable
	}
	t, ok := validation.Parse(sql)
	if !ok || len(digest) != 64 || !validValidationTarget(t) {
		return 0, ErrValidationUnavailable
	}
	d := e.explainOperatorAction(ctx, t.SQL())
	if d.Decision != PolicyDecisionExecute && !d.WindowOnly {
		return 0, ErrValidationUnavailable
	}
	ctx, cancel := e.approvalStage(ctx, d)
	defer cancel()
	var id int
	var created bool
	err := pgx.BeginTxFunc(ctx, e.pool, readCommitted, func(tx pgx.Tx) error {
		if err := boundApprovalLock(ctx, tx); err != nil {
			return err
		}
		p, err := validation.Inspect(ctx, tx, t)
		if err != nil {
			return fmt.Errorf("inspect validation target: %w", err)
		}
		if p.State == "unsupported" || p.State == "too_large" {
			return ErrValidationUnavailable
		}
		if !p.Pending() || p.Digest() != digest {
			return ErrValidationChanged
		}
		id, created, err = e.queueValidation(ctx, tx, p, userID, d)
		return err
	})
	if err != nil {
		return 0, err
	}
	if created {
		e.requestApproval(ctx, validationTitle(t), t.SQL(), "high", 0, id)
	}
	return id, nil
}

func (e *Executor) validationProvider() bool {
	cfg, _, enabled := e.policySnapshot()
	return cfg != nil && enabled &&
		(cfg.CloudEnvironment == "self-managed" || cfg.CloudEnvironment == "postgres")
}

func validValidationTarget(t validation.Target) bool {
	sql := t.SQL()
	return ValidateExecutorSQL(sql) == nil && ActionTypeForSQL(sql) == "alter_table" &&
		singleStatementTarget(sql) == t.Relation()
}

// Use the same normalized ALTER prefix as the executor whitelist. The separate
// rehearsed migration runner owns its CHECK steps, never a generic finding.
func requiresValidation(category string, detail map[string]any, sql string) bool {
	if category == validationKind || detail["source"] == validationSource {
		return true
	}
	upper := strings.ToUpper(normalizeSQLText(sql))
	return strings.HasPrefix(upper, "ALTER TABLE ") &&
		strings.HasPrefix(stripAlterTablePrefix(upper), "VALIDATE ")
}

func validationTitle(t validation.Target) string {
	return "Validate NOT NULL " + pgx.Identifier{t.Constraint}.Sanitize() + " on " + t.Relation()
}

func (e *Executor) queueValidation(ctx context.Context, tx pgx.Tx, p validation.Proof,
	userID int, d ActionPolicyDecision) (int, bool, error) {
	fid, err := validationFinding(ctx, tx, p)
	if err != nil {
		return 0, false, err
	}
	expires := time.Now().UTC().Add(askProposalTTL)
	meta := store.ActionProposalMetadata{
		ActionType: "alter_table", IdentityKey: validationKind + ":" + p.Digest(),
		PreconditionHash: p.Digest(), PolicyDecision: PolicyDecisionQueueApproval,
		Guardrails: d.Guardrails, ProposedBy: "user:" + strconv.Itoa(userID), ExpiresAt: &expires,
	}
	id, err := pendingValidationID(ctx, tx, fid, e.databaseID, p, meta)
	if err != nil {
		return 0, false, err
	}
	created := id == 0
	if created {
		id, err = store.ProposeTx(ctx, tx, e.databaseID, fid, p.Target.SQL(), "", "high", meta)
		if err != nil {
			return 0, false, err
		}
	}
	a := store.QueuedAction{ID: id, DatabaseID: e.databaseID, FindingID: fid,
		ActionType: meta.ActionType, ActionRisk: "high", ProposedSQL: p.Target.SQL(),
		ProposedBy: meta.ProposedBy, Guardrails: meta.Guardrails, IdentityKey: meta.IdentityKey,
		PreconditionHash: meta.PreconditionHash, PolicyDecision: meta.PolicyDecision}
	if err := e.bindValidationQuestion(ctx, tx, a, p, created); err != nil {
		return 0, false, err
	}
	return id, created, nil
}

// Scheduling may extend the expiry. Compare the exact claimed expiry separately
// with lockQueuedEffect, and retain every other proposal field across scheduling.
func validationRequest(a store.QueuedAction) store.ProposalRef {
	a.ExpiresAt = time.Time{}
	return a.ProposalRef()
}

func (e *Executor) bindValidationQuestion(ctx context.Context, tx pgx.Tx,
	a store.QueuedAction, p validation.Proof, created bool) error {
	tag, err := tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.findings
		SET detail=jsonb_set(detail,'{validation_request}',$2::jsonb)
		WHERE id=$1 AND status='open' AND acted_on_at IS NULL AND resolved_at IS NULL
		AND recommended_sql=$3 AND rollback_sql IS NULL
		AND ($4 OR detail->'validation_request'=$2::jsonb)`,
		a.FindingID, validationRequest(a), a.ProposedSQL, created)
	if err != nil {
		return fmt.Errorf("bind validation question: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrValidationChanged
	}
	// The finding upsert or queue lock may have waited for a running validation.
	d := e.explainOperatorAction(ctx, a.ProposedSQL)
	if !e.validationProvider() || (d.Decision != PolicyDecisionExecute && !d.WindowOnly) ||
		!slices.Equal(d.Guardrails, a.Guardrails) {
		return ErrValidationUnavailable
	}
	fresh, err := validation.Inspect(ctx, tx, p.Target)
	if err != nil {
		return fmt.Errorf("recheck validation question: %w", err)
	}
	if !fresh.Pending() || fresh.Digest() != a.PreconditionHash {
		return ErrValidationChanged
	}
	return nil
}

// The partial unique index on open findings serializes concurrent requests.
// Keep the original evidence immutable. A different incarnation needs its own review.
func validationFinding(ctx context.Context, tx pgx.Tx, p validation.Proof) (int, error) {
	const guidance = "Scan existing rows without editing them. If any value is NULL, ask the " +
		"data owner for the right value and review again. There is no automatic undo."
	var id int
	err := tx.QueryRow(ctx, `/* pg_sage executor */ INSERT INTO sage.findings AS f
		(category,severity,object_type,object_identifier,title,detail,recommendation,recommended_sql)
		VALUES ($1,'warning','table',$2,$3,jsonb_build_object(
			'source',$4::text,'proof',$5::text,'table',$6::text,'column',$7::text,
			'bytes',$8::bigint,'approval_required',true),$9,$10)
		ON CONFLICT (category,object_identifier) WHERE status='open'
		DO UPDATE SET last_seen=clock_timestamp()
		WHERE f.recommended_sql=EXCLUDED.recommended_sql AND f.rollback_sql IS NULL
			AND f.acted_on_at IS NULL AND f.resolved_at IS NULL
			AND f.detail-'bytes'-'validation_request'=EXCLUDED.detail-'bytes'
		RETURNING id`, validationKind, p.Target.Relation()+"|"+p.Digest(),
		validationTitle(p.Target), validationSource, p.Digest(), p.Target.Relation(),
		p.Column, p.Bytes, guidance, p.Target.SQL()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrValidationChanged
	}
	if err != nil {
		return 0, fmt.Errorf("save validation evidence: %w", err)
	}
	return id, nil
}

func pendingValidationID(ctx context.Context, tx pgx.Tx, fid int,
	databaseID *int, p validation.Proof, meta store.ActionProposalMetadata) (int, error) {
	var id int
	var same bool
	err := tx.QueryRow(ctx, `/* pg_sage executor */ SELECT id, COALESCE(
		status='pending' AND expires_at>clock_timestamp() AND finding_id=$1
		AND database_id IS NOT DISTINCT FROM $2::int AND proposed_sql=$3
		AND rollback_sql IS NULL AND action_type='alter_table' AND action_risk='high'
		AND precondition_hash=$4 AND identity_key=$5 AND proposed_by=$6
		AND proposed_via IS NULL AND principal_id IS NULL AND policy_decision=$7
		AND recommendation_id IS NULL AND recommendation_revision IS NULL
		AND reverts_action_id IS NULL AND content_hash IS NULL AND action_log_id IS NULL
		AND (cooldown_until IS NULL OR cooldown_until<=clock_timestamp())
		AND (snoozed_until IS NULL OR snoozed_until<=clock_timestamp())
		AND guardrails=$8::jsonb,false) AS same
		FROM sage.action_queue WHERE (finding_id=$1 OR identity_key=$5 OR proposed_sql=$3) AND (
			(status='pending' AND expires_at>clock_timestamp())
			OR status IN ('approved','scheduled','indeterminate','executed_but_unrecorded')
			OR cooldown_until>clock_timestamp())
		ORDER BY same,id DESC LIMIT 1 FOR UPDATE`, fid, databaseID, p.Target.SQL(),
		p.Digest(), meta.IdentityKey, meta.ProposedBy, meta.PolicyDecision, meta.Guardrails).
		Scan(&id, &same)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("check existing validation question: %w", err)
	case !same:
		return 0, ErrValidationUnavailable
	}
	return id, nil
}
