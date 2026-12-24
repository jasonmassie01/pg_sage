package changeplan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/policy"
)

// NeedingPerson is one plan, or one step of a plan, waiting on a person:
// a plan proposed or halted, a step awaiting its operator (plan-02d) or
// its own approval (plan-02b).
// StepOrdinal is 0 for the plan itself.
type NeedingPerson struct {
	PlanID      int64     `json:"plan_id"`
	Goal        string    `json:"goal"`
	Status      Status    `json:"status"`
	StepOrdinal int       `json:"step_ordinal,omitempty"`
	StepState   StepState `json:"step_state,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	Since       time.Time `json:"since"`
	Recovery    *Recovery `json:"recovery,omitempty"`
	HighRisk    bool      `json:"-"`
}

// maxNeedingPerson bounds ListNeedingPerson.
const maxNeedingPerson = 200

// ErrNeedingPersonLimit accompanies a usable but incomplete page of items.
var ErrNeedingPersonLimit = errors.New("changeplan: more waiting items than the inbox limit")

// HaltedRecoveryJoinSQL joins sage.plan p to its highest priority reversal r.
// Inbox and requester status must agree about the step and the rollback receipt.
//
// A checkpoint walk can reverse the regressed step but fail to reverse an
// earlier action. Report that failure once for the plan, ahead of ordinary
// halts and approvals, before applying the database's row limit. A reversal
// without regression can be routine. Include it only if it caused this halt.
const HaltedRecoveryJoinSQL = `LEFT JOIN LATERAL (
		SELECT CASE WHEN a.outcome IN ('rolled_back', 'reverted')
		            THEN 'reverted' ELSE st.state END AS state,
		       st.ordinal, st.action_log_id, st.verdict
		FROM sage.plan_step st
		LEFT JOIN sage.action_log a ON a.id = st.action_log_id
		WHERE p.status = 'halted' AND st.plan_id = p.id AND st.kind = 'action'
		  AND st.resumed_at IS NULL AND st.verdict IS NOT NULL
		  AND (st.state = 'failed' OR (st.state = 'reverted' AND
		       (st.verdict = 'regressed' OR st.ordinal::text = (
		           SELECT e.detail->>'ordinal' FROM sage.plan_event e
		           WHERE e.plan_id = p.id AND e.kind = 'halted' ORDER BY e.id DESC LIMIT 1))))
		ORDER BY (st.state = 'failed' AND COALESCE(a.outcome, '') NOT IN
		          ('rolled_back', 'reverted')) DESC, st.ordinal LIMIT 1
	) r ON true`

// Only classify steps attached to this page. Cap SQL per decision to avoid
// copying an entire fleet of proposed plans on every Inbox refresh. If the
// SQL cannot be checked in full the item takes the highest priority tier.
const maxInboxSQLBytes = 16 << 10

const personOrder = `ORDER BY (recovery = 'failed') DESC, (status = 'halted') DESC,
	updated_at, id, step`

const needingPersonSQL = `/* pg_sage */ WITH waiting AS (
	SELECT p.id, p.goal, p.status, 0 AS step, '' AS state, '' AS reason, p.updated_at,
		COALESCE(r.state, '') AS recovery, COALESCE(r.ordinal, 0), r.action_log_id,
		COALESCE(r.verdict, '')
	FROM sage.plan p ` + HaltedRecoveryJoinSQL + `
	WHERE p.status IN ('proposed', 'halted')
	UNION ALL
	SELECT p.id, p.goal, p.status, st.ordinal, st.state, st.state_reason, p.updated_at,
		'', 0, NULL, ''
	FROM sage.plan_step st JOIN sage.plan p ON p.id = st.plan_id
	WHERE st.state IN ('awaiting_operator', 'awaiting_approval')
	  AND p.status IN ('proposed', 'approved', 'running')
), page AS (
	SELECT * FROM waiting ` + personOrder + ` LIMIT $1
)
SELECT p.*, a.types, a.statements
FROM page p
LEFT JOIN LATERAL (
	SELECT array_agg(action_type ORDER BY ordinal) AS types,
	       array_agg(CASE WHEN bytes <= $2 THEN proposed_sql ELSE '' END
	                 ORDER BY ordinal) AS statements
	FROM (
		SELECT ordinal, action_type, proposed_sql, sum(octet_length(proposed_sql)) OVER () AS bytes
		FROM sage.plan_step st
		WHERE st.plan_id = p.id AND (p.step = 0 OR p.step = st.ordinal)
		  AND p.status <> 'halted' AND st.kind = 'action'
	) steps
) a ON true ` + personOrder

func highRiskDecision(types, statements []string) bool {
	if len(types) != len(statements) {
		return true
	}
	for i, t := range types {
		s := Step{Kind: KindAction, ActionType: t, ProposedSQL: statements[i]}
		if s.ProposedSQL == "" || StepRiskTier(s) == policy.RiskHigh {
			return true
		}
	}
	return false
}

// ListNeedingPerson returns plans and steps waiting on a person, with urgent
// recovery first. A capped listing returns its items with ErrNeedingPersonLimit.
func (s *Store) ListNeedingPerson(ctx context.Context) ([]NeedingPerson, error) {
	rows, err := s.pool.Query(ctx, needingPersonSQL, maxNeedingPerson+1, maxInboxSQLBytes)
	if err != nil {
		return nil, fmt.Errorf("changeplan: list what needs a person: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (NeedingPerson, error) {
		var n NeedingPerson
		var status, state, recovery, verdict string
		var step int
		var actionID *int64
		var types, statements []string
		err := r.Scan(&n.PlanID, &n.Goal, &status, &n.StepOrdinal, &state, &n.Reason,
			&n.Since, &recovery, &step, &actionID, &verdict, &types, &statements)
		n.HighRisk = highRiskDecision(types, statements)
		n.Status, n.StepState = Status(status), StepState(state)
		if recovery != "" {
			n.Recovery = newRecovery(StepState(recovery), step, actionID, Outcome(verdict))
		}
		return n, err
	})
	if err != nil {
		return nil, fmt.Errorf("changeplan: list what needs a person: %w", err)
	}
	if len(out) > maxNeedingPerson {
		return out[:maxNeedingPerson], ErrNeedingPersonLimit
	}
	return out, nil
}
