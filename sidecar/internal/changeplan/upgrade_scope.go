package changeplan

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/store"
)

// Only generated post-upgrade plans can carry ordered physical identities.
// Old plans have no target list. Their original hashes remain readable.
func (v *validator) upgradeScope() {
	p := v.plan
	targets := p.Scope.UpgradeTargets
	if len(targets) == 0 {
		return
	}
	if !p.hasUpgradeSource() || len(targets) != len(p.Steps) || len(targets) > p.stepLimit() {
		v.add(CodeEvidenceUnresolved, 0, "an upgrade plan needs one physical target per step")
		return
	}
	if err := p.checkRefreshStatements(); err != nil {
		v.add(CodeEvidenceUnresolved, 0, "%s", err)
	}
	seen := map[uint32]bool{}
	phase := p.RefreshCount()
	for _, s := range p.Steps {
		if s.Ordinal <= 0 || s.Ordinal > len(targets) {
			v.add(CodeEvidenceUnresolved, s.Ordinal, "no physical target for this upgrade step")
			continue
		}
		u := targets[s.Ordinal-1]
		if (u.Parent && s.ActionType != "analyze_table") ||
			(len(targets) > MaxSteps && s.Ordinal > phase && s.ActionType != "reindex_concurrently") ||
			!u.Valid() || u.Database != targets[0].Database || seen[u.Relation] ||
			s.Kind != KindAction || s.FindingID == nil ||
			(s.ActionType != "analyze_table" && s.ActionType != "reindex_concurrently") {
			v.add(CodeEvidenceUnresolved, s.Ordinal,
				"step %d needs a distinct relation in the reviewed upgrade database", s.Ordinal)
		}
		seen[u.Relation] = true
	}
}

func (p Plan) hasUpgradeSource() bool {
	return p.Origin == OriginGenerator && p.CreatedBy == "pg_sage post_upgrade" &&
		strings.HasPrefix(p.OriginRef, "post_upgrade:")
}

func (e *Engine) bindPlanFinding(ctx context.Context, p Plan, s Step, action store.QueuedAction,
	approver int) (context.Context, error) {
	finding := action.FindingID
	targets := p.Scope.UpgradeTargets
	if len(targets) > 0 {
		if !p.hasUpgradeSource() || len(targets) != len(p.Steps) ||
			s.Ordinal < 1 || s.Ordinal > len(targets) || s.FindingID == nil ||
			*s.FindingID != int64(finding) || !targets[s.Ordinal-1].Valid() {
			return ctx, ErrNotEngineRun
		}
		if action.DecidedBy == nil || *action.DecidedBy != approver || action.Status != "approved" {
			return ctx, ErrNotEngineRun
		}
		return executor.WithUpgradeStep(ctx, action, p.ID, s.ID, p.PlanHash, targets[s.Ordinal-1],
			func(c context.Context, tx pgx.Tx) error {
				return e.upgradeClaim(c, tx, p, s, action.ID)
			}), nil
	}
	if s.FindingID == nil {
		ctx = executor.WithPlanProposal(ctx, finding, p.ID, s.ID, p.PlanHash)
	}
	return ctx, nil
}

// Lock the live approval and claim in the transaction that records the intent.
// A delayed worker must never act on a plan changed after its queue handoff.
func (e *Engine) upgradeClaim(ctx context.Context, tx pgx.Tx, expected Plan, step Step,
	queueID int) error {
	if !e.cfg.Leader() || e.stopPause(ctx) != "" {
		return ErrNotEngineRun
	}
	p, err := lockPlan(ctx, tx, expected.ID)
	if err != nil {
		return err
	}
	if p.Status != StatusRunning || p.PlanHash != expected.PlanHash {
		return ErrNotEngineRun
	}
	if err = verifyOn(ctx, tx, p.ID); err != nil {
		return err
	}
	coverage, err := coverageNow(ctx, tx, p, step, nil)
	if err != nil {
		return err
	}
	if !coverage.Covered {
		return ErrNotApproved
	}
	var valid bool
	err = tx.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS(
		SELECT FROM sage.plan_step WHERE id=$1 AND plan_id=$2 AND queue_id=$3
		AND state='running' AND claimed_by=$4 AND claimed_until>clock_timestamp()
		AND action_log_id IS NULL AND proposed_sql=$5 AND finding_id=$6 FOR SHARE)`,
		step.ID, p.ID, queueID, e.cfg.Owner, step.ProposedSQL, step.FindingID).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrNotEngineRun
	}
	return nil
}
