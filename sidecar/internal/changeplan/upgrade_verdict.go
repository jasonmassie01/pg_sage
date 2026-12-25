package changeplan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Tie terminal success to the claimed queue, recorded intent, approved SQL
// and observed effect. Re-read under the plan lock before releasing dependents.
const upgradeReceiptSQL = `/* pg_sage */ SELECT a.before_state
 FROM sage.action_log a
 JOIN sage.execution_attempt x ON x.action_id=a.id AND x.finding_id=a.finding_id
 JOIN sage.action_queue q ON q.action_log_id=a.id AND q.finding_id=a.finding_id
 JOIN sage.action_outcome o ON o.action_log_id=a.id
 WHERE a.id=$1 AND a.finding_id=$2 AND a.sql_executed=$3 AND x.operation=$3
   AND x.state='recorded' AND x.settled_at IS NOT NULL AND a.action_type='analyze'
   AND a.before_state->'execution_attempt_id'=to_jsonb(x.id)
   AND x.pre_state#>>'{plan_proposal,plan_id}'=$4::bigint::text
   AND x.pre_state#>>'{plan_proposal,step_id}'=$5::bigint::text
   AND x.pre_state#>>'{plan_proposal,plan_hash}'=$6
   AND a.before_state->'plan_proposal'=x.pre_state->'plan_proposal'
   AND x.pre_state->'analyze_admission'=a.before_state->'analyze_admission'
   AND q.id=$7 AND q.status='executed' AND a.database_id IS NOT DISTINCT FROM $8::bigint
   AND ((o.verdict IN ('improved','neutral') AND a.outcome='success')
        OR (o.verdict='insufficient_evidence' AND a.outcome='unverifiable'))
 FOR SHARE OF a,x,q,o`

func (e *Engine) readStepVerdict(ctx context.Context, tx pgx.Tx, p Plan, s Step,
	now time.Time) ActionVerdict {
	v, err := e.cfg.Verdicts.VerdictForStep(ctx, s, now)
	if err == nil && len(p.Scope.UpgradeTargets) > 0 && s.ActionType == "analyze_table" {
		v, err = checkRefresh(ctx, tx, p, s, v)
	}
	if err == nil {
		return v
	}
	e.cfg.LogFn("plan", "plan %d step %d: read the verdict: %v", p.ID, s.Ordinal, err)
	return ActionVerdict{Detail: map[string]any{"reason": "could not read the verdict"}}
}

func checkRefresh(ctx context.Context, tx pgx.Tx, p Plan, s Step, v ActionVerdict) (
	ActionVerdict, error) {
	switch v.Verdict {
	case verify.OutcomeImproved, verify.OutcomeNeutral, verify.OutcomeInsufficient:
	case verify.OutcomeUnverifiable:
		if !v.noBaseline {
			return v, nil
		}
	default:
		return v, nil // preserve vetoes, pending observations and unknown outcomes
	}
	var state []byte
	err := tx.QueryRow(ctx, upgradeReceiptSQL, s.Runtime.ActionLogID, s.FindingID,
		s.ProposedSQL, p.ID, s.ID, p.PlanHash, s.Runtime.QueueID, p.DatabaseID).Scan(&state)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return v, fmt.Errorf("verify upgrade refresh receipt: %w", err)
	}
	targets := p.Scope.UpgradeTargets
	if err != nil || !p.hasUpgradeSource() || s.Ordinal < 1 || s.Ordinal > len(targets) ||
		!targets[s.Ordinal-1].ConfirmsAnalyze(state) {
		v.Verdict = verify.OutcomeUnverifiable
		v.Detail = map[string]any{"reason": "no matching recorded ANALYZE for the approved table"}
		return v, nil
	}
	if v.noBaseline {
		v.Verdict = verify.OutcomeInsufficient
	}
	if v.Detail == nil {
		v.Detail = make(map[string]any)
	}
	v.Detail["statistics_refresh_confirmed"] = true
	if v.Verdict == verify.OutcomeInsufficient {
		v.Detail["workload_benefit"] = "unmeasured"
	}
	return v, nil
}
