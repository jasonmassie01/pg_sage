package probes

import "fmt"

// Lock and transaction probes. Every query is fixed, schema-qualified,
// scoped to current_database() (fleet isolation) and bounded by LIMIT $1.
// No probe returns query text: only identities, states, modes and ages.

// relationName renders a relation oid as schema.table, independent of
// the probe's fixed search_path.
const relationName = `(SELECT pg_catalog.quote_ident(rn.nspname) || '.' ||
        pg_catalog.quote_ident(rc.relname)
    FROM pg_catalog.pg_class rc
    JOIN pg_catalog.pg_namespace rn ON rn.oid = rc.relnamespace
    WHERE rc.oid = %s)`

// Read order (activity-lock races). A backend reads every session's
// activity once per transaction, at its first read, while pg_locks and
// pg_blocking_pids() are read live: activity read before the lock state
// describes a session as it was before its lock (a root idle, in no
// transaction), and a waiter that queued since is missing. The lock
// probes therefore read the waits from pg_locks and the edges from
// pg_blocking_pids() first. activityAfter reads the activity of the
// sessions in them only once the live aggregate has read them all, after
// pg_stat_clear_snapshot() drops the snapshot waitsSQL's database filter
// took. A waiter counts only while that activity still shows the wait,
// and a hop to a session idle in no transaction is dropped (idleSQL).

// currentDatabaseOID is this database's oid, for sources that carry a
// database oid rather than its name.
const currentDatabaseOID = `(SELECT d.oid FROM pg_catalog.pg_database d
        WHERE d.datname = pg_catalog.current_database())`

// waitsSQL is each session's pending lock request, read live. A request
// on another database's objects, or of a session of another database, is
// left out before pg_blocking_pids() is read for it (each fleet
// database's probe would otherwise walk every other's row waits): a
// session's database never changes, so the activity read here, after
// pg_locks, places it, and activityAfter drops that read before any
// session is described. A session with no activity row (gone since) or
// no database stays, and stillWaiting checks it again.
const waitsSQL = `waits AS (
    SELECT DISTINCT ON (l.pid) l.pid, l.locktype, l.mode, l.relation
    FROM pg_catalog.pg_locks l
    LEFT JOIN LATERAL pg_catalog.pg_stat_get_activity(l.pid) AS s ON true
    WHERE NOT l.granted
      AND COALESCE(l.database, 0) IN (0, ` + currentDatabaseOID + `)
      AND COALESCE(s.datid, 0) IN (0, ` + currentDatabaseOID + `)
    ORDER BY l.pid, l.locktype
)`

// activityAfter renders the live and activity CTEs: live aggregates the
// pids (p.pid) from reads into one row and drops the activity snapshot,
// and activity reads each of those sessions' activity after that row.
func activityAfter(reads string) string {
	return `live AS (
    -- pg_stat_clear_snapshot() discards this transaction's statistics snapshot so
    -- that the sessions are read after the locks (later pg_stat_* reads read afresh)
    SELECT pg_catalog.array_agg(DISTINCT p.pid) AS pids,
           pg_catalog.pg_stat_clear_snapshot() AS fresh
    FROM ` + reads + `
    WHERE p.pid <> 0
),
activity AS (
    SELECT a.pid, a.datid, a.application_name, a.backend_type, a.state,
           a.wait_event_type, a.wait_event, a.xact_start, a.backend_start,
           a.state_change, a.query_id,a.query_start
    FROM live
    CROSS JOIN LATERAL pg_catalog.unnest(live.pids) AS p(pid)
    CROSS JOIN LATERAL pg_catalog.pg_stat_get_activity(p.pid) AS a
)`
}

// stillWaiting keeps a waiter whose activity (alias) shows the lock wait,
// in this database, and is not pg_sage's own.
func stillWaiting(alias string) string {
	return alias + ".wait_event_type = 'Lock'\n  AND " + alias + ".datid = " +
		currentDatabaseOID + "\n  AND " + notSelf(alias)
}

// idleSQL lists, from activity, the client backends idle in no
// transaction and the sessions waiting for an advisory lock. Such a
// backend waits for no lock and holds none but a session advisory lock,
// so a hop to it that pg_blocking_pids() showed before the activity was
// read is gone (noIdleHop), unless it is the root and the session before
// it waits for an advisory lock.
const idleSQL = `idle AS (
    SELECT COALESCE(pg_catalog.array_agg(a.pid) FILTER (WHERE a.state = 'idle'
               AND a.backend_type = 'client backend'), '{}') AS pids,
           COALESCE(pg_catalog.array_agg(a.pid) FILTER (
               WHERE a.wait_event = 'advisory'), '{}') AS on_advisory
    FROM activity a
)`

// noIdleHop keeps a chain (alias.chain, with idle joined) none of whose
// hops leads to a session idleSQL lists, but for an advisory root.
func noIdleHop(alias string) string {
	c := alias + ".chain"
	return `NOT EXISTS (SELECT 1 FROM pg_catalog.generate_subscripts(` + c + `, 1) AS i
        WHERE i > 1 AND ` + c + `[i] = ANY (idle.pids)
          AND (i < pg_catalog.cardinality(` + c + `)
               OR ` + c + `[i - 1] <> ALL (idle.on_advisory)))`
}

// lockChainsSQL is the M0 lock-chain walk (analyzer.ProbeLockChains)
// without query text: each root blocker with its chain depth and the
// number of sessions it blocks, directly or transitively. v2: a pg_sage
// session waiting for a lock starts no chain (it is not a blocked
// application session); pg_sage as a blocker stays visible. v3: the
// activity is read after the chains (Read order above).
var lockChainsSQL = `/* pg_sage sre:lock_chains v3 */
WITH RECURSIVE ` + waitsSQL + `,
lock_chain AS (
    SELECT w.pid AS blocked_pid, b.pid AS blocker_pid, 1 AS depth,
           ARRAY[w.pid, b.pid] AS chain
    FROM waits w
    CROSS JOIN LATERAL pg_catalog.unnest(pg_catalog.pg_blocking_pids(w.pid)) AS b(pid)
    UNION ALL
    SELECT lc.blocked_pid, u.pid, lc.depth + 1, lc.chain || u.pid
    FROM lock_chain lc
    CROSS JOIN LATERAL pg_catalog.unnest(
        pg_catalog.pg_blocking_pids(lc.blocker_pid)) AS u(pid)
    WHERE u.pid <> ALL (lc.chain) AND lc.depth < 10
),
` + activityAfter("lock_chain lc CROSS JOIN LATERAL pg_catalog.unnest(lc.chain) AS p(pid)") + `,
` + idleSQL + `,
waiting AS (
    SELECT lc.* FROM lock_chain lc
    JOIN activity sa ON sa.pid = lc.blocked_pid
    CROSS JOIN idle
    WHERE ` + stillWaiting("sa") + `
      AND ` + noIdleHop("lc") + `
),
roots AS (
    SELECT DISTINCT blocker_pid AS root_pid FROM waiting
    WHERE blocker_pid NOT IN (SELECT blocked_pid FROM waiting)
)
SELECT r.root_pid,
       CASE WHEN r.root_pid = 0 THEN 'prepared_xact' ELSE 'backend' END AS root_kind,
       sa.state AS root_state,
       sa.backend_start AS root_backend_start,
       EXTRACT(EPOCH FROM pg_catalog.clock_timestamp() - sa.xact_start)::float8
           AS root_xact_age_s,
       sa.query_id AS root_query_id,
       max(lc.depth)::int8 AS chain_depth,
       count(DISTINCT lc.blocked_pid)::int8 AS total_blocked
FROM roots r
JOIN waiting lc ON lc.blocker_pid = r.root_pid
    OR (r.root_pid = ANY (lc.chain) AND lc.blocked_pid <> r.root_pid)
LEFT JOIN activity sa ON sa.pid = r.root_pid AND r.root_pid <> 0
GROUP BY r.root_pid, sa.state, sa.backend_start, sa.xact_start, sa.query_id
ORDER BY total_blocked DESC, r.root_pid
LIMIT $1`

// lockGraphSQL returns one row per wait edge: the waiting session, the
// lock it requests, and each session (or prepared transaction, pid 0)
// that blocks it. v2: pg_sage's own waiting sessions are not edges (an
// approved cancel must never target an application session for them).
// v3: the activity is read after the edges (Read order above), and the
// requested lock comes from the same pg_locks read as the waiter. That
// read precedes the edges, so requests reads pg_locks again after them
// (OFFSET 0 keeps it a lateral read of live, which exists only after
// every edge), and an edge stays only while its waiter still requests the
// lock reported: one that moved to another lock meanwhile would show its
// old lock beside its new blockers. A blocker idle in no transaction
// holds no lock but an advisory one (idleSQL).
var lockGraphSQL = `/* pg_sage sre:lock_graph v4 */
WITH ` + waitsSQL + `,
edges AS (
    SELECT w.pid AS waiter_pid, w.locktype, w.mode, w.relation, bp.pid AS edge_blocker
    FROM waits w
    CROSS JOIN LATERAL pg_catalog.unnest(pg_catalog.pg_blocking_pids(w.pid)) AS bp(pid)
),
` + activityAfter("edges e CROSS JOIN LATERAL (VALUES (e.waiter_pid), (e.edge_blocker)) "+
	"AS p(pid)") + `,
requests AS (
    SELECT r.pid, r.locktype, r.mode, r.relation
    FROM live
    CROSS JOIN LATERAL (
        SELECT l.pid, l.locktype, l.mode, l.relation FROM pg_catalog.pg_locks l
        WHERE NOT l.granted AND l.pid = ANY (live.pids)
        OFFSET 0) AS r
    WHERE live.pids IS NOT NULL
)
SELECT w.pid AS waiter_pid,
       w.backend_start AS waiter_backend_start,
       w.state AS waiter_state,
       EXTRACT(EPOCH FROM pg_catalog.clock_timestamp() - w.xact_start)::float8
           AS waiter_xact_age_s,
       e.locktype AS lock_type,
       e.mode AS requested_mode,
       ` + fmt.Sprintf(relationName, "e.relation") + ` AS relation,
       e.edge_blocker AS blocker_pid,
       CASE WHEN e.edge_blocker = 0 THEN 'prepared_xact' ELSE 'backend' END AS blocker_kind,
       b.backend_start AS blocker_backend_start,
       b.state AS blocker_state,
       COALESCE(b.wait_event_type = 'Lock', false) AS blocker_waiting,
       EXTRACT(EPOCH FROM pg_catalog.clock_timestamp() - b.xact_start)::float8
           AS blocker_xact_age_s,
       EXTRACT(EPOCH FROM pg_catalog.clock_timestamp() - b.state_change)::float8
           AS blocker_state_age_s,
       b.query_start AS blocker_query_start, b.query_id AS blocker_query_id
FROM edges e
JOIN requests r ON r.pid = e.waiter_pid AND r.locktype = e.locktype AND r.mode = e.mode
    AND r.relation IS NOT DISTINCT FROM e.relation
JOIN activity w ON w.pid = e.waiter_pid
LEFT JOIN activity b ON b.pid = e.edge_blocker AND e.edge_blocker <> 0
WHERE ` + stillWaiting("w") + `
  AND (b.state = 'idle' AND b.backend_type = 'client backend'
       AND e.locktype <> 'advisory') IS NOT TRUE
ORDER BY w.pid, e.edge_blocker
LIMIT $1`

// longTransactionsSQL (v2) lists the application's open transactions;
// pg_sage's own (statement-timeout bounded) are not the workload.
var longTransactionsSQL = `/* pg_sage sre:long_transactions v2 */
SELECT a.pid, a.backend_start, a.state,
       EXTRACT(EPOCH FROM pg_catalog.clock_timestamp() - a.xact_start)::float8
           AS xact_age_s,
       EXTRACT(EPOCH FROM pg_catalog.clock_timestamp() - a.state_change)::float8
           AS state_age_s,
       COALESCE(a.wait_event_type = 'Lock', false) AS waiting,
       a.query_id,
       pg_catalog.age(a.backend_xmin)::int8 AS backend_xmin_age
FROM pg_catalog.pg_stat_activity a
WHERE a.datname = pg_catalog.current_database()
  AND a.xact_start IS NOT NULL
  AND a.pid <> pg_catalog.pg_backend_pid()
  AND a.backend_type = 'client backend'
  AND ` + notSelf("a") + `
ORDER BY a.xact_start, a.pid
LIMIT $1`

const preparedXactsSQL = `/* pg_sage sre:prepared_xacts v1 */
SELECT pg_catalog.md5(p.gid) AS gid_hash,
       p.owner::text AS owner,
       EXTRACT(EPOCH FROM pg_catalog.clock_timestamp() - p.prepared)::float8
           AS prepared_age_s,
       pg_catalog.age(p.transaction)::int8 AS xid_age
FROM pg_catalog.pg_prepared_xacts p
WHERE p.database = pg_catalog.current_database()
ORDER BY p.prepared
LIMIT $1`

const backendIdentitySQL = `/* pg_sage sre:backend_identity v1 */
SELECT a.pid, a.backend_start, a.state, a.backend_type,
       EXTRACT(EPOCH FROM pg_catalog.clock_timestamp() - a.xact_start)::float8
           AS xact_age_s,
       a.query_id
FROM pg_catalog.pg_stat_activity a
WHERE a.pid = $2 AND a.backend_start = $3
  AND a.datname = pg_catalog.current_database()
LIMIT $1`

func lockChainsSpec() Spec {
	return versioned(needsStats(spec(LockChains, FamilyLocks, ArgsNone,
		Variant{MinVersion: 140000, SQL: lockChainsSQL})), "v3")
}

func lockGraphSpec() Spec {
	return versioned(needsStats(spec(LockGraph, FamilyLocks, ArgsNone,
		Variant{MinVersion: 140000, SQL: lockGraphSQL})), "v4")
}

func longTransactionsSpec() Spec {
	return versioned(needsStats(spec(LongTransactions, FamilyLocks, ArgsNone,
		Variant{MinVersion: 140000, SQL: longTransactionsSQL})), "v2")
}

func preparedXactsSpec() Spec {
	return spec(PreparedXacts, FamilyLocks, ArgsNone, Variant{MinVersion: 140000,
		SQL: preparedXactsSQL})
}

func backendIdentitySpec() Spec {
	return needsStats(spec(BackendIdentity, FamilyLocks, ArgsBackend, Variant{MinVersion: 140000,
		SQL: backendIdentitySQL}))
}
