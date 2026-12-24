package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/store"
)

// Resolve the owning table, including the table of a proposed index drop.
// Never let a free-form label or the client expand an answer's scope.
func (e *Executor) AnswerTarget(ctx context.Context, sql, severity string) (store.AnswerTarget, error) {
	action, ok := permission.ForAction(ActionTypeForSQL(sql))
	key := store.AnswerTarget{Database: e.databaseName, SQL: sql, Kind: string(action.Kind), Urgency: "plan"}
	if !ok || key.Kind == "" {
		key.Kind = "change"
	}
	switch severity {
	case "critical":
		key.Urgency = "now"
	case "info":
		key.Urgency = "tidy"
	}
	if !ok || action.Purpose != permission.Change || !typedTargetSQL(sql) {
		return key, nil
	}
	switch action.Kind {
	case permission.Upkeep, permission.IndexAdd, permission.IndexRemove, permission.TableSettings:
	default:
		return key, nil
	}
	t, err := readEffectTarget(ctx, e.pool, sql)
	if err != nil {
		return key, err
	}
	if t.TableOID == 0 {
		return key, nil
	}
	err = e.pool.QueryRow(ctx, `SELECT format('%I.%I',n.nspname,c.relname)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE c.oid=$1 AND c.relkind IN ('r','p','m')`, t.TableOID).Scan(&key.Object)
	if errors.Is(err, pgx.ErrNoRows) {
		return key, nil
	}
	if err != nil {
		return key, fmt.Errorf("read answer target: %w", err)
	}
	key.Table = true
	return key, nil
}

// Most databases have no applicable answers. Do not inspect a busy
// relation unless an operator has actually set a hold.
func (e *Executor) priorAnswer(ctx context.Context, sql, severity string) (string, error) {
	if e.permissions == nil || strings.TrimSpace(sql) == "" {
		return "", nil
	}
	var anyAnswers bool
	err := e.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sage.change_answer
		WHERE database_name=$1 AND approved_at IS NULL)`, e.databaseName).Scan(&anyAnswers)
	if err != nil || !anyAnswers {
		return "", err
	}
	key, err := e.AnswerTarget(ctx, sql, severity)
	if err != nil {
		return "", err
	}
	return store.AnswerState(ctx, e.pool, key)
}

func (e *Executor) answerFinding(ctx context.Context, f analyzer.Finding) (analyzer.Finding, bool) {
	state, err := e.priorAnswer(ctx, f.RecommendedSQL, f.Severity)
	if err != nil {
		e.logFn("executor", "read prior answer for %q: %v", f.Title, err)
		return f, false
	}
	switch state {
	case "never_here", "not_now":
		return f, false
	case "more_urgent":
		f = withApprovalReason(f, "This has become more urgent since you said not now.")
	case "you_decided":
		f = withApprovalReason(f, "You asked to review this change again.")
	}
	return f, true
}

// Repeat this check after waiting for a lease. A new refusal can stop a
// self-initiated change, never authorize one. Explicit approvals take
// their own intent path and remain bound to the approved revision.
func (e *Executor) checkAnswer(ctx context.Context, intent ActionIntent,
	decision ActionPolicyDecision) (ActionPolicyDecision, error) {
	req := intent.Request
	if e.permissions == nil || intent.Lease == nil || req.Rollback || policy.IsNarrowing(req) {
		return decision, nil
	}
	severity := intent.Lease.Severity
	if req.Deadline != nil && req.Deadline.Urgency == policy.UrgencyCritical {
		severity = "critical"
	}
	state, err := e.priorAnswer(ctx, req.SQL, severity)
	if err != nil {
		return decision, fmt.Errorf("check operator answer: %w", err)
	}
	if state == "" {
		return decision, nil
	}
	decision.Decision = PolicyDecisionQueueApproval
	decision.BlockedReason = string(policy.ReasonApprovalRequired)
	decision.Detail = "This change needs a new decision."
	return decision, &WithheldError{Decision: decision, Reauthorized: true}
}
