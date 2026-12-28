package migration

import (
	"context"
	"regexp"

	"github.com/pg-sage/sidecar/internal/selfmonitor"
)

const tableStatsSQL = `
SELECT c.reltuples::bigint,
       c.relpages::bigint * current_setting('block_size')::bigint
FROM   pg_catalog.pg_class c
JOIN   pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE  c.relname = $1
  AND  n.nspname = $2`

func (ra *RiskAssessor) fetchTableStats(
	ctx context.Context, risk *DDLRisk,
) {
	if risk.RuleID == "ddl_index_not_concurrent" {
		b := scriptWords(risk.Statement).indexBuild()
		note, err := ra.checkIndex(ctx, b, risk)
		if note != "" {
			risk.indexNote, risk.SafeAlternative = note, ""
		}
		if err != nil || note == "" {
			risk.noteReadErr(err)
			return
		}
		// Even an ineligible concurrent target can have a blocking plain build.
	}
	schema := schemaOrPublic(risk.SchemaName)
	row := ra.catalog().QueryRow(ctx, tableStatsSQL, risk.TableName, schema)
	if err := row.Scan(&risk.EstimatedRows, &risk.TableSizeBytes); err != nil {
		risk.noteReadErr(err)
		ra.logFn("debug",
			"migration: table stats unavailable for %s.%s: %v",
			schema, risk.TableName, err)
		return
	}
	risk.Measured.TableStats = true
	// reltuples = -1 means "never analyzed" (PG14+): size unknown.
	risk.StatsKnown = risk.EstimatedRows >= 0
}

// activeQueriesSQL counts other active backends in THIS database whose
// query mentions the table as a whole word. PostgreSQL ARE uses \y for
// a word boundary; \b is a backspace (G7-B02). pg_sage's own sessions
// (probes, EXPLAINs and plan captures run application query text) are
// not load the DDL competes with, and neither is the DDL's own backend
// ($2, 0 when unknown, which matches no backend).
var activeQueriesSQL = `
SELECT COUNT(*)::int,
       COALESCE(MAX(EXTRACT(EPOCH FROM now() - query_start)), 0)
FROM   pg_stat_activity
WHERE  state = 'active'
  AND  pid <> pg_backend_pid()
  AND  pid <> $2
  AND  datname = current_database()
  AND  query ~* $1
  AND  ` + selfmonitor.ActivityExclusionSQL("")

func (ra *RiskAssessor) fetchActiveQueries(
	ctx context.Context, risk *DDLRisk,
) {
	pattern := `\y` + quoteARE(risk.TableName) + `\y`
	row := ra.catalog().QueryRow(ctx, activeQueriesSQL, pattern, risk.SessionPID)
	if err := row.Scan(&risk.ActiveQueries, &risk.LongestQuerySec); err != nil {
		risk.noteReadErr(err)
		ra.logFn("debug",
			"migration: active query check failed for %s: %v",
			risk.TableName, err)
		return
	}
	risk.Measured.Activity = true
}

var areSpecial = regexp.MustCompile(`[\\.^$|?*+()\[\]{}]`)

// quoteARE escapes regex metacharacters for a PostgreSQL ARE pattern.
func quoteARE(s string) string {
	return areSpecial.ReplaceAllStringFunc(s, func(m string) string {
		return `\` + m
	})
}

// pendingLocksSQL counts ungranted locks on the table in THIS database;
// pg_locks is cluster-wide and relation OIDs collide across databases
// (G7-B17). A pg_sage session waiting (under lock_timeout) is not an
// application waiter. Each waiter's activity is read after pg_locks
// (LATERAL), so a waiter with no activity row has exited and is not
// counted. Joined to pg_stat_activity instead, a plan that read the
// activity first gave a pg_sage session that connected and queued in
// between no row, and its NULL application_name passed the exclusion.
var pendingLocksSQL = `
SELECT COUNT(*)::int
FROM   pg_locks l
JOIN   pg_class c ON c.oid = l.relation
JOIN   pg_namespace n ON n.oid = c.relnamespace
CROSS JOIN LATERAL pg_stat_get_activity(l.pid) a
WHERE  NOT l.granted
  AND  ` + selfmonitor.ActivityExclusionSQL("a") + `
  AND  l.database = (SELECT oid FROM pg_database
                      WHERE datname = current_database())
  AND  c.relname = $1
  AND  n.nspname = $2`

func (ra *RiskAssessor) fetchPendingLocks(
	ctx context.Context, risk *DDLRisk,
) {
	schema := schemaOrPublic(risk.SchemaName)
	row := ra.catalog().QueryRow(ctx, pendingLocksSQL, risk.TableName, schema)
	if err := row.Scan(&risk.PendingLocks); err != nil {
		risk.noteReadErr(err)
		ra.logFn("debug",
			"migration: pending lock check failed for %s.%s: %v",
			schema, risk.TableName, err)
		return
	}
	risk.Measured.PendingLocks = true
}

const replicationLagSQL = `
SELECT COALESCE(
  (SELECT MAX(EXTRACT(EPOCH FROM replay_lag)) FROM pg_stat_replication),
  0
)`

func (ra *RiskAssessor) fetchReplicationLag(
	ctx context.Context, risk *DDLRisk,
) {
	row := ra.catalog().QueryRow(ctx, replicationLagSQL)
	if err := row.Scan(&risk.ReplicationLag); err != nil {
		risk.noteReadErr(err)
		ra.logFn("debug",
			"migration: replication lag query failed: %v", err)
		return
	}
	risk.Measured.ReplicationLag = true
}

func schemaOrPublic(s string) string {
	if s == "" {
		return "public"
	}
	return s
}
