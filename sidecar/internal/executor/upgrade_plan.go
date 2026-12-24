package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/store"
	"github.com/pg-sage/sidecar/internal/verify"
)

// UpgradeTarget records one approved relation in the upgraded cluster.
// Include the filenode so a rewrite under a stable name and OID also stops.
type UpgradeTarget struct {
	Database uint32 `json:"database_oid"`
	Relation uint32 `json:"relation_oid"`
	Node     uint32 `json:"relfilenode"`
	Parent   bool   `json:"partitioned_parent,omitempty"`
}

func (u UpgradeTarget) Valid() bool {
	return u.Database > 0 && u.Relation > 0 && (u.Node == 0) == u.Parent
}

// CheckRefreshItem uses the action connection. Only definite exclusions
// are skippable. A transport error leaves the item pending for the next tick.
func (e *Executor) CheckRefreshItem(ctx context.Context, sql string, u UpgradeTarget) (string, error) {
	cfg, _, _ := e.policySnapshot()
	name := analyzeRelation(sql)
	if !u.Valid() || cfg == nil || name == "" || e.actionDB() == nil {
		return "", errUpgradeApproval
	}
	a, err := readAnalyzeTable(ctx, e.actionDB(), name, cfg.Tuner.AnalyzeMaxTableMB)
	switch {
	case errors.Is(err, errTargetChanged):
		return "This table was replaced.", nil
	case errors.Is(err, ErrMaintenancePrivilegeMissing), errors.Is(err, errAnalyzeGuard):
		return err.Error(), nil
	case err != nil:
		return "", err
	case a.Database != u.Database:
		return "", errUpgradeApproval
	case a.Relation != u.Relation || a.Node != u.Node || a.Parent != u.Parent:
		return "This table was replaced.", nil
	}
	return "", nil
}

// ConfirmsAnalyze verifies physical execution separately from any claim of
// workload benefit. A reset counter can leave a valid refresh inconclusive.
func (u UpgradeTarget) ConfirmsAnalyze(raw []byte) bool {
	var s immediateState
	if !u.Valid() || json.Unmarshal(raw, &s) != nil || s.Admission == nil ||
		s.Admission.analyzeTarget != (analyzeTarget{Database: u.Database, Relation: u.Relation,
			Node: u.Node}) {
		return false
	}
	var o verify.Outcome
	s.judgeAnalyze(&o)
	return o.Verdict == verify.OutcomeImproved || o.Verdict == verify.OutcomeNeutral ||
		o.Verdict == verify.OutcomeInsufficient
}

type upgradePlanKey struct{}

type upgradeStep struct {
	target UpgradeTarget
	queue  store.QueuedAction
	claim  func(context.Context, pgx.Tx) error
}

// WithUpgradeStep is set by the engine only after the exact claimed queue
// item matches the approved plan. The live decision is still required.
func WithUpgradeStep(ctx context.Context, q store.QueuedAction, plan, step int64, hash string,
	target UpgradeTarget, check func(context.Context, pgx.Tx) error) context.Context {
	ctx = WithPlanProposal(ctx, q.FindingID, plan, step, hash)
	return context.WithValue(ctx, upgradePlanKey{}, upgradeStep{target, q, check})
}

var errUpgradeApproval = errors.New("review the upgrade plan and run its approved step")

func (e *Executor) checkUpgradeFinding(ctx context.Context, id int, f manualFinding,
	sql string) error {
	u, bound := ctx.Value(upgradePlanKey{}).(upgradeStep)
	target := u.target
	if !bound && f.category != "post_upgrade" {
		return nil
	}
	marker, ok := ctx.Value(proposalKey{}).(planProposal)
	if !ok || !bound || !e.sameUpgradeRegistration(u.queue.DatabaseID) ||
		u.claim == nil || u.queue.ProposedSQL != sql ||
		marker.Finding != id || id <= 0 || marker.PlanID <= 0 ||
		marker.StepID <= 0 || marker.Hash == "" || !target.Valid() || f.category != "post_upgrade" {
		return errUpgradeApproval
	}
	if isAnalyzeStatement(sql) {
		// The admission also repeats these checks against the action connection.
		d := detailMap(f.detail)
		if analyzeRelation(sql) == "" || !matchesAnalyzeOID(d["analyze_dbid"], target.Database) ||
			!matchesAnalyzeOID(d["analyze_relid"], target.Relation) ||
			!matchesStorage(d, target.Node, target.Parent) {
			return errUpgradeApproval
		}
		return nil
	}
	if target.Parent {
		return errUpgradeApproval
	}
	var detail struct {
		Index UpgradeTarget `json:"upgrade_index"`
	}
	if json.Unmarshal(f.detail, &detail) != nil || detail.Index != target {
		return errUpgradeApproval
	}
	return e.checkUpgradeIndex(ctx, sql, target)
}

// A plan written before enrollment, or for a deregistered runtime, cannot
// authorize maintenance after a role or database registration changed.
func (e *Executor) sameUpgradeRegistration(id *int) bool {
	e.policyMu.RLock()
	defer e.policyMu.RUnlock()
	if e.databaseID == nil || id == nil {
		return e.databaseID == nil && id == nil
	}
	return *id > 0 && *e.databaseID == *id
}

// CONCURRENTLY runs outside a transaction. Re-resolve the index in the
// action database under its acting role before dispatch.
const upgradeIndexSQL = `/* pg_sage executor */
SELECT EXISTS (
  SELECT FROM pg_catalog.pg_class c
  JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
  JOIN pg_catalog.pg_database d ON d.datname=current_database()
  JOIN pg_catalog.pg_index i ON i.indexrelid=c.oid
  JOIN pg_catalog.pg_class t ON t.oid=i.indrelid
  WHERE d.oid=$1 AND c.oid=$2 AND c.relfilenode=$3
    AND c.relkind='i' AND c.relpersistence<>'t' AND i.indisvalid AND i.indisready
    AND pg_catalog.format('%I.%I', n.nspname, c.relname)=$4
    AND (pg_catalog.pg_has_role(t.relowner,'USAGE')
      OR CASE WHEN current_setting('server_version_num')::int >= 170000
        THEN pg_catalog.has_table_privilege(t.oid,'MAINTAIN') ELSE false END)
)`

func (e *Executor) checkUpgradeIndex(ctx context.Context, sql string, u UpgradeTarget) error {
	name, ok := strings.CutPrefix(sql, "REINDEX INDEX CONCURRENTLY ")
	if !ok || name == "" || e.actionDB() == nil {
		return errUpgradeApproval
	}
	var matches bool
	if err := e.actionDB().QueryRow(ctx, upgradeIndexSQL, u.Database, u.Relation, u.Node, name).
		Scan(&matches); err != nil {
		return fmt.Errorf("check the upgrade plan index and maintenance role: %w", err)
	}
	if !matches {
		return errUpgradeApproval
	}
	return nil
}
