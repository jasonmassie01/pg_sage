package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/optimizer"
)

// PriorBuild describes a previous build of this index shape, under any name.
type PriorBuild struct {
	ActionID int64
	EndedAt  time.Time
	How      string
	Reason   string
}

// Read newest first so a later, deliberate removal is known before we
// consider a missing OID. A failed DROP does not establish deliberate removal.
const priorBuildSQL = `/* pg_sage executor */
SELECT a.id, coalesce(a.measured_at,a.executed_at), a.action_type,
       a.sql_executed, coalesce(a.rollback_reason,''), a.outcome,
       EXISTS (SELECT FROM sage.verification v WHERE v.action_log_id=a.id
               AND v.verdict IN ('revert','unverifiable'))
FROM sage.action_log a
WHERE a.executed_at >= now()-interval '365 days'
  AND ((a.action_type='create_index' AND (
         a.outcome='rolled_back' OR
         (a.outcome IN ('success','monitoring','unverifiable')
          AND a.before_state->>'created_index_oid' IS NOT NULL
          AND NOT EXISTS (SELECT FROM pg_catalog.pg_index i
             WHERE i.indexrelid=(a.before_state->>'created_index_oid')::oid))))
    OR (a.action_type IN ('drop_index','replace_index')
        AND a.outcome IN ('success','monitoring','unverifiable')))
ORDER BY a.executed_at DESC, a.id DESC`

func (e *Executor) priorBuild(ctx context.Context, sql string) (*PriorBuild, error) {
	if e.controlDB() == nil {
		return nil, errors.New("index history unavailable")
	}
	if _, err := optimizer.ParseIndexDDL(sql); err != nil {
		return nil, err
	}
	rows, err := e.controlDB().Query(ctx, priorBuildSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dropped := map[[2]string]bool{}
	for rows.Next() {
		var b PriorBuild
		var kind, statement, outcome string
		var automatic bool
		err := rows.Scan(&b.ActionID, &b.EndedAt, &kind, &statement, &b.Reason, &outcome, &automatic)
		if err != nil {
			return nil, err
		}
		if kind != "create_index" {
			markDropped(dropped, kind, statement)
			continue
		}
		match, err := optimizer.SameIndexIdea(sql, statement)
		if err != nil {
			return nil, err
		}
		if !match {
			continue
		}
		if outcome == "rolled_back" {
			b.How = "undone_by_person"
			if automatic {
				b.How = "undone_by_pg_sage"
			}
			return &b, nil
		}
		spec, err := optimizer.ParseIndexDDL(statement)
		if err != nil {
			return nil, err
		}
		if !dropped[[2]string{spec.TableSchema, spec.Name}] {
			b.How = "removed_outside"
			return &b, nil
		}
	}
	return nil, rows.Err()
}

func markDropped(dropped map[[2]string]bool, kind, statement string) {
	if kind == "replace_index" {
		_, statement, _ = optimizer.SplitIndexReplaceSQL(statement)
	}
	if target, ok := droppedIndexTarget(statement); ok {
		if p := splitQualifiedIdentifier(target); len(p) == 2 {
			dropped[[2]string{p[0], p[1]}] = true
		}
	}
}

const previousIndexBuild = "previous_index_build"
const indexHistoryUnavailable = "index_history_unavailable"

// An explicit, authorized operator decision is the only way past a prior
// undo. A custom authorizer alone is not evidence of operator approval.
func (e *Executor) rebuildDecision(
	ctx context.Context, intent ActionIntent, d ActionPolicyDecision,
) ActionPolicyDecision {
	if d.Decision != PolicyDecisionExecute ||
		(intent.Authorize != nil && intent.TargetLease != nil && intent.TargetLease.Operator) {
		return d
	}
	sql := intentStatement(intent)
	switch ActionTypeForSQL(sql) {
	case "create_index_concurrently":
	case ActionTypeReplaceIndex:
		sql, _, _ = optimizer.SplitIndexReplaceSQL(sql)
	default:
		return d
	}
	read, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	b, err := e.priorBuild(read, sql)
	switch {
	case err != nil:
		d.BlockedReason = indexHistoryUnavailable
		d.Detail = "Index history could not be checked. Review this build before trying it."
	case b != nil:
		d.BlockedReason = previousIndexBuild
		d.Detail = fmt.Sprintf("This index was removed after pg_sage built it "+
			"(action %d, %s). Approve to build it again.", b.ActionID, b.EndedAt.Format("2 Jan 2006"))
	default:
		return d
	}
	d.Decision = PolicyDecisionQueueApproval
	d.RequiresApproval = true
	d.Guardrails = append(d.Guardrails, d.BlockedReason)
	return d
}

func rebuildApproval(d ActionPolicyDecision) bool {
	return d.Decision == PolicyDecisionQueueApproval &&
		(d.BlockedReason == previousIndexBuild || d.BlockedReason == indexHistoryUnavailable)
}
