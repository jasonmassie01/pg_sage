package changeplan

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/executor"
)

const maxRefreshItems = 10000

// RefreshCount returns the length of the generated statistics phase. Each item
// keeps its own immutable SQL, evidence, queue identity, execution claim and receipt.
// A partial or malformed scope never lifts the limit on a normal plan.
func (p Plan) RefreshCount() int {
	if !p.hasUpgradeSource() || len(p.Scope.UpgradeTargets) != len(p.Steps) {
		return 0
	}
	n := 0
	for _, s := range p.Steps {
		if s.ActionType != "analyze_table" {
			break
		}
		if s.Kind != KindAction || s.Ordinal != n+1 || n >= maxRefreshItems {
			return 0
		}
		n++
	}
	return n
}

// The fifty-step budget is unchanged outside a generated statistics phase.
func (p Plan) stepLimit() int {
	n := p.RefreshCount()
	if n < MaxSteps {
		return MaxSteps
	}
	return n + MaxSteps - 1
}

var errLegacyRefresh = errors.New("this plan was made by an older version. Make a new one")

func (p Plan) checkRefreshStatements() error {
	if !p.hasUpgradeSource() {
		return nil
	}
	for _, s := range p.Steps {
		if s.ActionType == "analyze_table" && !executor.SingleAnalyze(s.ProposedSQL) {
			return errLegacyRefresh
		}
	}
	return nil
}

type refreshChecker interface {
	CheckRefreshItem(context.Context, string, executor.UpgradeTarget) (string, error)
}

// Short plans retain the original stop-on-change contract. Large phases
// isolate a missing table, without letting a dependent rebuild past it.
func (e *Engine) checkPhaseItem(ctx context.Context, tx pgx.Tx, p Plan, s Step) (bool, error) {
	n := p.RefreshCount()
	if n < MaxSteps || s.Ordinal < 1 || s.Ordinal > len(p.Steps) {
		return false, nil
	}
	var why string
	var err error
	if s.Ordinal <= n {
		check, ok := e.cfg.Executor.(refreshChecker)
		if !ok {
			return false, errors.New("the executor cannot recheck the upgrade target")
		}
		why, err = check.CheckRefreshItem(ctx, s.ProposedSQL, p.Scope.UpgradeTargets[s.Ordinal-1])
	} else {
		why, err = checkRefreshDependency(ctx, tx, p, s)
	}
	if err != nil || why == "" {
		return false, err
	}
	return true, e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StatePending,
		StateSkipped, stepWrite{reason: why})
}

func checkRefreshDependency(ctx context.Context, tx pgx.Tx, p Plan, s Step) (string, error) {
	idx := p.Scope.UpgradeTargets[s.Ordinal-1]
	var table uint32
	err := tx.QueryRow(ctx, `/* pg_sage */ SELECT indrelid
		FROM pg_catalog.pg_index WHERE indexrelid=$1`, idx.Relation).Scan(&table)
	if errors.Is(err, pgx.ErrNoRows) {
		return "This index was replaced.", nil
	}
	if err != nil {
		return "", fmt.Errorf("identify table before index rebuild: %w", err)
	}
	for i, target := range p.Scope.UpgradeTargets[:p.RefreshCount()] {
		if target.Relation == table && p.Steps[i].Runtime.State == StateKept {
			return "", nil
		}
	}
	return "The table required by this index was not refreshed.", nil
}
