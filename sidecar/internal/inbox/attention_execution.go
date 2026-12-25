package inbox

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// The partial open-attempt index excludes the entire settled ledger. An
// attempt is the durable receipt even when its finding, action or queue row
// is absent. Only link an earlier recovery action if its database and both
// of the original persisted statements still match. Never display them.
const openAttemptsSQL = `/* pg_sage */ SELECT e.id,e.state,e.effect_kind,e.started_at,
 e.operation,coalesce(e.source_action_id,0),coalesce(e.finding_id,0),
 coalesce(e.recommendation_id,0),a.id IS NOT NULL,statement_timestamp()
 FROM sage.execution_attempt e
 LEFT JOIN sage.action_log a ON e.effect_kind='recovery' AND a.id=e.source_action_id
  AND a.database_id IS NOT DISTINCT FROM nullif($2::integer,0)
  AND a.executed_at<=e.started_at AND a.sql_executed=e.pre_state->>'source_sql'
  AND coalesce(a.rollback_sql,'')=e.pre_state->>'stored_inverse'
 WHERE e.database_name=$1 AND e.state IN ('indeterminate','executed_but_unrecorded')
 ORDER BY (e.state='executed_but_unrecorded') DESC,e.started_at,e.id`

type openAttempt struct {
	id, source, finding, recommendation int64
	state, kind, operation              string
	started, due                        time.Time
	linked                              bool
}

// Elapsed time permits inspection only. It cannot prove that a backend has
// stopped. A concurrent build may have hours left after the usual DDL cutoff.
func (a *openAttempt) overdue(e *executor.Executor, now time.Time) bool {
	a.due = a.started.Add(e.ApplyTimeoutFor(a.operation))
	a.operation = ""
	return now.After(a.due)
}

func executionAttention(ctx context.Context, i *fleet.DatabaseInstance) ([]Item, error) {
	rows, err := i.Pool.Query(ctx, openAttemptsSQL, i.Name, i.DatabaseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var a openAttempt
		var now time.Time
		if err := rows.Scan(&a.id, &a.state, &a.kind, &a.started, &a.operation, &a.source,
			&a.finding, &a.recommendation, &a.linked, &now); err != nil {
			return nil, err
		}
		if a.id < 1 || a.started.IsZero() {
			return nil, ErrUnavailable
		}
		if !a.overdue(i.Executor, now) {
			continue
		}
		if len(out) == attentionCap {
			return out, errSourceLimited
		}
		out = append(out, a.item(i.Name))
	}
	return out, rows.Err()
}

func effectName(name string) string {
	switch name {
	case "finding", "recovery", "backend_cancel", "retention", "exposure",
		"custodian", "policy", "migration":
		return name
	}
	// Custom effect labels are not instructions and may include private data.
	return "other"
}

func (a openAttempt) item(db string) Item {
	id := attentionID(a.id)
	meta := &Attention{Category: uncertainExecution, Owner: "operator", Task: "recover",
		Change: "unknown", State: a.state, AttemptID: id, SourceActionID: attentionID(a.source),
		FindingID: attentionID(a.finding), RecommendationID: attentionID(a.recommendation),
		EffectKind: effectName(a.kind)}
	link := href("actions", "tab", "executed", "database", db)
	if a.linked && meta.SourceActionID != "" {
		meta.ActionID = meta.SourceActionID
		link = href("actions", "action", meta.ActionID, "database", db)
	}
	title := "Check whether the change ran"
	if a.state == "executed_but_unrecorded" {
		title = "Reconcile a change missing its action record"
	}
	return Item{Kind: KindAdvice, ID: "attempt-" + id, Database: db, Title: title,
		Why: "Inspect attempt #" + id + " in sage.execution_attempt. Check backend activity, " +
			"object identity and the action history. Keep the execution fence in place until " +
			"the outcome is proven. Do not retry or undo the change.",
		Risk: RiskHigh, CreatedAt: a.started, DueAt: &a.due, Href: link,
		Source: "sage.execution_attempt", Attention: meta}
}
