package changeplan

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/pgconf"
	"github.com/pg-sage/sidecar/internal/store"
)

// prepareFinding runs inside the transaction recording the approved start.
// The hash covers the original citations. Keep the generated finding ID in
// the signed start's event, never in a hashed field of the existing plan.
func (e *Engine) prepareFinding(ctx context.Context, tx pgx.Tx, p Plan, s Step) (int64, error) {
	if s.FindingID != nil {
		if *s.FindingID <= 0 {
			return 0, errors.New("invalid finding identity")
		}
		return *s.FindingID, nil
	}
	target, err := e.citedTarget(ctx, p, s)
	if err != nil {
		return 0, err
	}
	detail := map[string]any{"plan_id": p.ID, "step_id": s.ID, "plan_hash": p.PlanHash,
		"pack_hash": p.PackHash, "evidence_ids": s.EvidenceIDs, "database": e.cfg.Database,
		"database_id": p.DatabaseID, "target": target, "origin": p.Origin, "origin_ref": p.OriginRef,
		"target_queryids": s.TargetQueryIDs}
	// JSON text binds without a prepared statement (exec or simple protocol).
	text, err := planJSON(detail)
	if err != nil {
		return 0, fmt.Errorf("encode the pack proposal detail: %w", err)
	}
	var id int64
	err = tx.QueryRow(ctx, `/* pg_sage */ INSERT INTO sage.findings
  (category,severity,object_type,object_identifier,title,detail,
   recommendation,recommended_sql,rollback_sql)
  VALUES ('plan_proposal','info','plan_step',$1,$2,$3::jsonb,$4,$5,NULLIF($6,''))
  RETURNING id`, PlanStepKey(p.ID, s.ID), truncate(p.Goal, 200), text,
		"Approved plan proposal on "+target, s.ProposedSQL, s.RollbackSQL).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("record the approved pack proposal: %w", err)
	}
	return id, nil
}

func (e *Engine) citedTarget(ctx context.Context, p Plan, s Step) (string, error) {
	if len(s.EvidenceIDs) == 0 || !workpack.ValidSHA(p.PackHash) {
		return "", errors.New("pack action requires a stored evidence pack and citations")
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	_, pack, err := workpack.Load(ctx, e.cfg.Pool, p.PackHash)
	if err != nil {
		return "", fmt.Errorf("load the approved evidence pack: %w", err)
	}
	h, err := pack.Header()
	if err != nil || h.Database != e.cfg.Database || pack.ContentSHA256 != p.PackHash {
		return "", errors.New("the approved pack no longer matches the target database")
	}
	for _, id := range s.EvidenceIDs {
		if _, err := workpack.Resolve(pack, id); err != nil {
			return "", err
		}
	}
	if _, t, ok := newIndexOf(s); ok && s.ActionType == "create_index_concurrently" &&
		slices.Contains(s.EvidenceIDs, "schema/table/"+t) {
		return t, nil
	}
	if name, _, ok := settingTarget(s); ok && slices.Contains(s.EvidenceIDs, "setting/"+name) {
		return name, nil
	}
	return "", errors.New("unsupported pack operation or missing exact target citation")
}

func settingTarget(s Step) (string, string, bool) {
	if s.Metric != MetricReadback || !pgconf.ExecutableGUC(s.Setting) {
		return "", "", false
	}
	if a, ok := pgconf.ParseAlterSystem(s.ProposedSQL); ok && s.ActionType == "alter_system_guc" {
		return a.Name, a.Value, !a.Reset && a.Name == s.Setting
	}
	if a, ok := pgconf.ParseAlterDatabase(s.ProposedSQL); ok && s.ActionType == "alter_database_guc" {
		return a.Name, a.Value, !a.Reset && a.Name == s.Setting
	}
	return "", "", false
}

// Reuse the same finding even when a crash preceded queue insertion.
func (e *Engine) stepFinding(ctx context.Context, p Plan, s Step) (int, error) {
	if s.FindingID != nil && *s.FindingID > 0 {
		return int(*s.FindingID), nil
	}
	var id int
	err := e.cfg.Pool.QueryRow(ctx, `/* pg_sage */ SELECT f.id FROM sage.plan_event ev
  JOIN sage.findings f ON f.id=(ev.detail->>'proposal_finding_id')::bigint
  WHERE ev.plan_id=$1 AND ev.step_id=$2 AND ev.plan_hash=$3
   AND ev.detail->>'to'='starting' AND f.category='plan_proposal'
   AND f.object_identifier=$4 AND f.recommended_sql=$5
   AND COALESCE(f.rollback_sql,'')=$6 AND f.detail->>'plan_hash'=$3
   AND f.detail->>'pack_hash'=$7 AND f.status='open'
  ORDER BY ev.id DESC LIMIT 1`, p.ID, s.ID, p.PlanHash, PlanStepKey(p.ID, s.ID),
		s.ProposedSQL, s.RollbackSQL, p.PackHash).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("read the approved pack proposal: %w", err)
	}
	return id, nil
}

func (e *Engine) matchQueue(ctx context.Context, p Plan, s Step, q store.QueuedAction) error {
	finding, err := e.stepFinding(ctx, p, s)
	if err != nil {
		return err
	}
	if q.IdentityKey != PlanStepKey(p.ID, s.ID) || q.ActionType != s.ActionType ||
		q.FindingID != finding || q.ProposedSQL != s.ProposedSQL || q.RollbackSQL != s.RollbackSQL ||
		(q.DatabaseID == nil) != (p.DatabaseID == nil) ||
		(q.DatabaseID != nil && *q.DatabaseID != *p.DatabaseID) {
		return errors.New("the queued operation no longer matches the approved plan")
	}
	return verifyOn(ctx, e.cfg.Pool, p.ID)
}
