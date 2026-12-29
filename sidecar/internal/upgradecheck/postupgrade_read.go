package upgradecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/extschema"
)

// What the post-upgrade plan is built from, read in one bounded READ ONLY
// transaction: the stored brief, the tables and their rights, the indexes
// whose collation version differs now, and the live top statements.

// Read one extra row so a capped inventory is never silently reported as complete.
const maxLiveTables = 10000

// maintainExpr says whether the current role may ANALYZE (and, without
// dbOwner, REINDEX) the relation whose oid is rel: the MAINTAIN privilege
// from PostgreSQL 17, before it ownership, a superuser or, for ANALYZE,
// the database owner.
func maintainExpr(major int, rel string, dbOwner bool) string {
	super := `(SELECT r.rolsuper FROM pg_catalog.pg_roles r WHERE r.rolname = current_user)`
	if major >= 17 && !dbOwner {
		return `(pg_catalog.has_table_privilege(` + rel + `, 'MAINTAIN') OR ` + super + `)`
	}
	expr := `(pg_catalog.pg_has_role((SELECT c2.relowner FROM pg_catalog.pg_class c2
		WHERE c2.oid = ` + rel + `), 'USAGE') OR ` + super
	if major >= 17 {
		expr += ` OR pg_catalog.has_table_privilege(` + rel + `, 'MAINTAIN')
			OR pg_catalog.pg_has_role('pg_maintain', 'USAGE')`
	}
	if dbOwner {
		expr += ` OR pg_catalog.pg_has_role((SELECT d.datdba FROM pg_catalog.pg_database d
			WHERE d.datname = current_database()), 'USAGE')`
	}
	return expr + `)`
}

// PG18 can import planner statistics. A never-analyzed table has an
// unknown row estimate (-1) even when the heap has no pages. Check the
// main fork in that case, ignoring indexes and TOAST. Partitioned parents
// have no heap, so check the leaves they would sample.
func liveTablesSQL(major int) string {
	return Tag + `SELECT pg_catalog.format('%I.%I', n.nspname, c.relname),
  (SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database()),
  c.oid, c.relfilenode,
  NOT c.relispopulated OR c.relisshared OR (c.relkind='r' AND EXISTS (
      SELECT FROM pg_catalog.pg_inherits WHERE inhparent=c.oid)),
  c.relkind='p',
  current_setting('server_version_num')::int >= 180000
    AND (c.reltuples > 0 OR (c.reltuples < 0 AND
      CASE WHEN c.relkind='p' THEN EXISTS (
        SELECT FROM pg_catalog.pg_partition_tree(c.oid) t
        WHERE t.isleaf AND pg_catalog.pg_relation_size(t.relid) > 0)
      ELSE pg_catalog.pg_relation_size(c.oid) > 0 END))
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_stats st
      WHERE st.schemaname=n.nspname AND st.tablename=c.relname),
  CASE WHEN c.relkind = 'p' THEN COALESCE((SELECT pg_catalog.sum(
      pg_catalog.pg_table_size(t.relid)) FROM pg_catalog.pg_partition_tree(c.oid) t),
    0)::bigint ELSE pg_catalog.pg_table_size(c.oid) END, ` + maintainExpr(major, "c.oid", true) + `
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p', 'm') AND c.relpersistence <> 't'
  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'sage')
  AND n.nspname !~ '^pg_toast'
ORDER BY 1 LIMIT ` + strconv.Itoa(maxLiveTables+1)
}

// readLiveTables lists the user tables (including partition leaves,
// pg_sage's own schema left out) with their size (a partitioned table's
// is its partitions', which its ANALYZE reads) and the role's rights.
func readLiveTables(ctx context.Context, tx pgx.Tx, major int) ([]LiveTable, error) {
	rows, err := tx.Query(ctx, liveTablesSQL(major))
	if err != nil {
		return nil, fmt.Errorf("read the tables: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LiveTable, error) {
		var t LiveTable
		err := r.Scan(&t.Name, &t.DatabaseOID, &t.OID, &t.Node, &t.Unsupported,
			&t.Parent, &t.NeedsRefresh,
			&t.Bytes, &t.CanMaintain)
		return t, err
	})
}

// readChangedIndexes is the brief's reindex query on the upgraded server,
// with the role's right to rebuild each index.
func readChangedIndexes(ctx context.Context, tx pgx.Tx, major int) ([]LiveIndex, error) {
	rows, err := tx.Query(ctx, Tag+`SELECT x.idx, x.tbl, x.plain_key, x.colls, x.total,
        (SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database()),
        c.oid, c.relfilenode, `+
		maintainExpr(major, "pg_catalog.to_regclass(x.tbl)", false)+`
		FROM (`+reindexSQL(major)+`) AS x(idx, tbl, colls, plain_key, total)
		JOIN pg_catalog.pg_class c ON c.oid=pg_catalog.to_regclass(x.idx)
		ORDER BY x.idx`, maxLiveTables)
	if err != nil {
		return nil, fmt.Errorf("read the indexes whose collation version differs: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LiveIndex, error) {
		var ix LiveIndex
		err := r.Scan(&ix.Index, &ix.Table, &ix.PlainTextKey, &ix.Collation, &ix.Total,
			&ix.DatabaseOID, &ix.OID, &ix.Node, &ix.CanMaintain)
		return ix, err
	})
}

// loadBrief reads only the chosen target. A different major can skip
// entire text-processing boundaries and require different maintenance.
func loadBrief(ctx context.Context, tx pgx.Tx, database string, newMajor int) (*Brief,
	error) {
	var doc []byte
	err := tx.QueryRow(ctx, storeTag+`SELECT brief FROM sage.upgrade_briefs
		WHERE database = $1 AND target_major = $2 ORDER BY built_at DESC, id DESC
		LIMIT 1`, database, newMajor).Scan(&doc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the stored upgrade brief: %w", err)
	}
	var b Brief
	if err := json.Unmarshal(doc, &b); err != nil {
		return nil, fmt.Errorf("decode the stored upgrade brief: %w", err)
	}
	return &b, nil
}

// Older briefs could lack a source major. Preserve their live-verified
// drift candidates only for targets preceding either text boundary.
func (b Brief) matchesMove(database string, ch VersionChange) bool {
	if b.Database != database || b.Target.Major != ch.NewMajor() {
		return false
	}
	if b.Source.Major == 0 {
		return ch.NewMajor() < ftsProviderMajor
	}
	return b.Source.Major == majorOf(ch.Old)
}

// liveTopQueries are the busiest statements since the upgrade, the
// targets when the brief records none; best effort (none on any error).
func liveTopQueries(ctx context.Context, tx pgx.Tx) []int64 {
	var out []int64
	_ = catalogread.InSavepoint(ctx, tx, func(sp pgx.Tx) error {
		rel, err := extschema.StatementsRel(ctx, sp, "pg_stat_statements")
		if err != nil {
			return err
		}
		stmts, err := readStatementTimes(ctx, sp, rel)
		for _, s := range stmts {
			if len(out) < maxPostUpgradeTargets && isQuery(s.Text) {
				out = append(out, s.QueryID)
			}
		}
		return err
	})
	return out
}

// read gathers the plan's input in one READ ONLY transaction.
func (p *PostUpgrade) read(ctx context.Context, database string, ch VersionChange) (
	postUpgradeInput, error) {
	in := postUpgradeInput{Database: database, DatabaseID: p.opts.DatabaseID, Change: ch,
		MaxTableBytes: p.opts.MaxTableBytes}
	tx, err := catalogread.Begin(ctx, p.opts.Pool, catalogread.Timeouts{
		Statement: p.opts.StatementTimeout, Lock: time.Second})
	if err != nil {
		return in, fmt.Errorf("post-upgrade plan: begin the read: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	live, err := readSource(ctx, tx)
	if err != nil {
		return in, fmt.Errorf("post-upgrade plan: %w", err)
	}
	if in.Brief, err = loadBrief(ctx, tx, database, ch.NewMajor()); err != nil {
		return in, fmt.Errorf("post-upgrade plan: %w", err)
	}
	if in.Brief != nil && !in.Brief.matchesMove(database, ch) {
		in.Brief = nil
	}
	// Ignore patch drift. A second upgrade or rollback invalidates the
	// earlier cutover's maintenance policy and its object evidence.
	if live.major != ch.NewMajor() {
		in.MismatchedMajor = live.major
		return in, nil
	}
	if in.Tables, err = readLiveTables(ctx, tx, live.major); err != nil {
		return in, fmt.Errorf("post-upgrade plan: %w", err)
	}
	if in.Reindex, err = readChangedIndexes(ctx, tx, live.major); err != nil {
		return in, fmt.Errorf("post-upgrade plan: %w", err)
	}
	if in.LiveText, err = destinationText(ctx, tx, live, ch); err != nil {
		return in, fmt.Errorf("post-upgrade plan: check current text dependencies: %w", err)
	}
	in.Fallback = liveTopQueries(ctx, tx)
	return in, nil
}

// Use the target database's provider and current objects, but the actual
// movement between majors. Keep these observations separate from the saved
// brief. Only the brief and the matching live key can justify a proposal.
func destinationText(ctx context.Context, tx pgx.Tx, live source, ch VersionChange) (
	*ReindexSection, error) {
	old, target := majorOf(ch.Old), Target{Major: live.major}
	if textBoundary(old, target.Major) == "" || live.locProvider == "c" {
		return nil, nil
	}
	live.major, live.versionNum = old, ch.Old
	in := input{src: live, target: target}
	u5, err := runOne(ctx, tx, check{"U5", "Text", checkCollations}, in)
	if err != nil {
		return nil, err
	}
	rep := Report{SourceMajor: old, Target: target, Checks: []Check{u5}}
	risks := reindexSection(rep, briefFacts{})
	return &risks, nil
}

const raiseFindingSQL = `/* pg_sage post_upgrade_finding */
INSERT INTO sage.findings AS f (category, severity, object_type, object_identifier, title,
    detail, recommendation, recommended_sql, rollback_sql, status, last_seen,
    occurrence_count)
VALUES ($1, 'warning', $2, $3, $4, $5, $6, $7, '', 'open', now(), 1)
ON CONFLICT (category, object_identifier) WHERE status = 'open' DO UPDATE SET
    title = EXCLUDED.title, detail = EXCLUDED.detail,
    recommendation = EXCLUDED.recommendation, recommended_sql = EXCLUDED.recommended_sql,
    last_seen = now(), occurrence_count = f.occurrence_count + 1
RETURNING id`

// raiseFinding opens (or refreshes) the finding a step cites, in pg_sage's
// own sage.findings, under bounded timeouts.
func raiseFinding(ctx context.Context, conn *pgxpool.Conn, f postUpgradeFinding) (int64,
	error) {
	detail, err := json.Marshal(f.Detail)
	if err != nil {
		return 0, fmt.Errorf("post-upgrade plan: encode finding %s: %w", f.Ident, err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("post-upgrade plan: raise finding %s: %w", f.Ident, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var id int64
	_, err = tx.Exec(ctx, storeTag+"SET LOCAL statement_timeout = '5s'")
	if err == nil {
		_, err = tx.Exec(ctx, storeTag+"SET LOCAL lock_timeout = '5s'")
	}
	if err == nil {
		err = tx.QueryRow(ctx, raiseFindingSQL, PostUpgradeCategory, f.ObjectType, f.Ident,
			f.Title, detail, f.Recommendation, f.SQL).Scan(&id)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return 0, fmt.Errorf("post-upgrade plan: raise finding %s: %w", f.Ident, err)
	}
	return id, nil
}
