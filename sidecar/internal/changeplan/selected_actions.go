package changeplan

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const CodeInvalidActionOrdinals = "invalid_action_ordinals"

// Step mode can grant a bounded list of otherwise eligible actions. Nothing
// in this list substitutes for a mandatory independent approval. A reader
// that predates the list recognizes mode step and grants no plan coverage.
func (d Decision) checkActionOrdinals(limit int) error {
	if d.ActionOrdinals == nil {
		return nil
	}
	if d.Mode != ModeStep || len(d.ActionOrdinals) == 0 || len(d.ActionOrdinals) > limit {
		return refuse(CodeInvalidActionOrdinals,
			"action_ordinals requires step mode and 1 to %d actions", limit)
	}
	last := 0
	for _, n := range d.ActionOrdinals {
		if n <= last || n > limit {
			return refuse(CodeInvalidActionOrdinals,
				"choose distinct actions from 1 to %d in stage order", limit)
		}
		last = n
	}
	return nil
}

// Re-evaluate under the same plan lock as the decision. If a hold disappears
// between display and approval the request still contains the smaller set.
// At execution, current holds always take precedence over plan coverage.
func (d Decision) checkSelection(ctx context.Context, tx pgx.Tx, p Plan) error {
	if d.ActionOrdinals == nil {
		return nil
	}
	settings, err := readSettingContexts(ctx, tx, p.Steps)
	if err != nil {
		return err
	}
	holds, err := readModelHolds(ctx, tx, p)
	if err != nil {
		return err
	}
	eligible := make(map[int]bool, len(p.Steps))
	for _, step := range p.Steps {
		if step.Kind != KindAction {
			continue
		}
		eligible[step.Ordinal] = !stepCoverage(step, nil, false, settings,
			holds[step.ID]).NeedsOwnApproval
	}
	for _, n := range d.ActionOrdinals {
		if !eligible[n] {
			return refuse(CodeInvalidActionOrdinals,
				"stage %d cannot be included in this approval. Review the plan again", n)
		}
	}
	return nil
}

// ErrPriorChanged refuses a release that would activate independent
// decisions made since the operator read the plan. It voids no decision.
var ErrPriorChanged = errors.New("changeplan: independent approvals changed")

// checkPriorSteps runs inside the plan row lock shared with ApproveStep.
// A reviewed request is scoped to the exact hash and list of live stages
// seen by the approver. Older direct API calls may omit the precondition.
func (d Decision) checkPriorSteps(ctx context.Context, tx pgx.Tx, p Plan) error {
	if d.ReviewedSteps == "" {
		return nil
	}
	var current string
	err := tx.QueryRow(ctx, `/* pg_sage */ SELECT COALESCE(
		string_agg(st.ordinal::text, ',' ORDER BY st.ordinal), 'none')
		FROM sage.plan_step_approval a JOIN sage.plan_step st
		ON st.plan_id = a.plan_id AND st.id = a.step_id
		WHERE a.plan_id = $1 AND a.plan_hash = $2 AND a.voided_at IS NULL`,
		p.ID, d.PlanHash).Scan(&current)
	if err != nil {
		return fmt.Errorf("read separate approvals: %w", err)
	}
	if current != d.ReviewedSteps {
		return ErrPriorChanged
	}
	return nil
}
