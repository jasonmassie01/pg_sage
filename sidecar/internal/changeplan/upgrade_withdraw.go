package changeplan

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

const checkUpgrade = "Check the upgraded database before replacing this proposal."

// WithdrawStaleUpgrade records an obsolete generated proposal in the caller's
// receipt transaction. The plan, rather than a possibly incomplete finding,
// supplies the identities. A decision or edit by a person ends our authority.
func WithdrawStaleUpgrade(ctx context.Context, tx pgx.Tx, id int64, version int) error {
	p, err := lockPlan(ctx, tx, id)
	if err != nil {
		return err
	}
	n := len(p.Steps)
	if p.Status != StatusProposed || !p.hasUpgradeSource() || p.PauseReason != "" {
		return nil
	}
	if n == 0 || len(p.Scope.UpgradeTargets) != n || PlanHash(p) != p.PlanHash {
		return setPause(ctx, tx, p, checkUpgrade)
	}
	ids := make([]uint32, n)
	nodes := make([]uint32, n)
	names := make([]string, n)
	db := p.Scope.UpgradeTargets[0].Database
	for i, s := range p.Steps {
		u := p.Scope.UpgradeTargets[i]
		name, ok := upgradeObject(s, u.Parent, version)
		if !u.Valid() || u.Database != db || s.Ordinal != i+1 || !ok {
			return setPause(ctx, tx, p, checkUpgrade)
		}
		ids[i], nodes[i], names[i] = u.Relation, u.Node, name
	}
	var changed bool
	err = tx.QueryRow(ctx, changedUpgrade, id, version, p.OriginRef, db, ids, nodes, names).
		Scan(&changed)
	if err != nil {
		return fmt.Errorf("read original proposal targets: %w", err)
	}
	if !changed {
		return setPause(ctx, tx, p, checkUpgrade)
	}
	return voidLocked(WithActor(ctx, p.CreatedBy), tx, p, "upgrade_target_changed")
}

// Only read a name stored by this generator. Never execute any stored text.
func upgradeObject(s Step, parent bool, version int) (string, bool) {
	prefix := "ANALYZE "
	switch {
	case s.ActionType == "reindex_concurrently" && !parent:
		prefix = "REINDEX INDEX CONCURRENTLY "
	case s.ActionType != "analyze_table":
		return "", false
	case parent && version >= 180000:
		prefix = "ANALYZE ONLY "
	}
	name, ok := strings.CutPrefix(s.ProposedSQL, prefix)
	return name, ok && name != ""
}

const changedUpgrade = `/* pg_sage */ SELECT
    $3::text='post_upgrade:'||current_database()||':'||$2::int::text
    AND NOT EXISTS (SELECT FROM sage.plan_event
        WHERE plan_id=$1 AND kind IN ('edited','approved'))
    AND (current_setting('server_version_num')::int/10000 <> $2::int/10000
        OR (SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())<>$4::oid
        OR EXISTS (
            SELECT FROM unnest($5::oid[], $6::oid[], $7::text[]) AS t(rel,node,name)
            LEFT JOIN pg_catalog.pg_class c ON c.oid=t.rel
            LEFT JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
            WHERE c.oid IS NULL OR c.relfilenode<>t.node
               OR (n.oid IS NOT NULL AND pg_catalog.format('%I.%I',n.nspname,c.relname)<>t.name)
        ))`
