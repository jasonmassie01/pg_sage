package analyzer

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/selfmonitor"
	"github.com/pg-sage/sidecar/internal/trouble"
)

// LockChain represents a single root-blocker and all sessions it blocks.
type LockChain struct {
	StateChange, TransactionStart, WaiterStart time.Time
	WaiterPID                                  int
	MaySignal                                  bool
	Protected                                  bool      `json:"protected,omitempty"`
	OnlyAdvisory                               bool      `json:"only_advisory,omitempty"`
	RootBlockerPID                             int       `json:"root_blocker_pid"`
	RootBlockerQuery                           string    `json:"root_blocker_query"`
	RootBlockerState                           string    `json:"root_blocker_state"`
	RootBlockerApp                             string    `json:"root_blocker_app"`
	RootBlockerSince                           time.Time `json:"root_blocker_since"`
	// RootBlockerBackendStart and RootBlockerQueryID pin the exact session
	// and statement so an approved cancel/terminate can be re-verified
	// against pg_stat_activity (PIDs are reused).
	RootBlockerBackendStart time.Time `json:"root_blocker_backend_start"`
	RootBlockerQueryID      int64     `json:"root_blocker_query_id"`
	LockedRelation          string    `json:"locked_relation"`
	LockedRelations         []string  `json:"locked_relations,omitempty"`
	TotalRelations          int       `json:"total_relations,omitempty"`
	BlockerMode             string    `json:"blocker_mode"`
	ChainDepth              int       `json:"chain_depth"`
	BlockedPIDs             []int     `json:"blocked_pids"`
	TotalBlocked            int       `json:"total_blocked"`
	// DirectWaiters counts, per pid in the tree, the sessions waiting
	// directly on it (depth-1 edges): the queue behind a waiting DDL.
	DirectWaiters map[int]int `json:"direct_waiters,omitempty"`
	// StrongWaitPID names a strong relation waiter, even without migration tracking.
	StrongWaitPID int `json:"strong_wait_pid,omitempty"`
	// OldestWaitSince is the earliest actual lock wait of a blocked session.
	OldestWaitSince time.Time `json:"oldest_wait_since,omitempty"`
}

// isSafeProcess returns true if the given PID or application name matches
// pg_sage's own backend or a configured safe pattern (e.g. replication,
// patroni). Safe processes still produce findings but never get kill SQL.
//
// ownPID only identifies a single pool connection, so we also match any
// backend whose application_name contains "pg_sage" — every sidecar pool
// connection is tagged with application_name=pg_sage at pool setup.
func isSafeProcess(appName string, pid int, ownPID int, patterns []string) bool {
	if pid == ownPID {
		return true
	}
	lower := strings.ToLower(appName)
	if strings.Contains(lower, "pg_sage") || strings.Contains(lower, "pg_dump") ||
		strings.Contains(lower, "pg_basebackup") || strings.Contains(lower, "pg_restore") {
		return true
	}
	for _, p := range patterns {
		if strings.Contains(lower, strings.ToLower(p)) {
			return true
		}
	}
	return false
}

// currentDatabaseOID is the monitored database's oid, for sources that
// carry a database oid rather than its name.
const currentDatabaseOID = `(SELECT d.oid FROM pg_database d
        WHERE d.datname = current_database())`

// lockChainQuery is the recursive CTE that walks pg_blocking_pids() to
// find every root blocker and the tree of sessions it blocks. Only
// sessions waiting in the monitored database start a chain:
// pg_stat_activity is cluster-wide, and without the filter one fleet
// database reported (and paged on) another database's blocking. A
// pg_sage session waiting for a lock is not a blocked application session
// (it waits under lock_timeout) and starts no chain; pg_sage as a blocker
// stays visible (isSafeProcess keeps it from kill SQL).
//
// Read order (activity-lock races): a backend reads every session's
// activity once per transaction, while pg_locks and pg_blocking_pids()
// are read live. The waiters therefore come from pg_locks, the chains
// from pg_blocking_pids(), and only once the live aggregate has read them
// all is the activity read that describes the sessions, after
// pg_stat_clear_snapshot() drops the snapshot the waiters' database
// filter took: a session's database never changes, so a waiter of
// another database is left out before its chain is walked. A waiter
// starts a chain only if its activity still shows the lock wait, in this
// database, and is not pg_sage's own; a chain with a hop to a client
// backend idle in no transaction (which waits for no lock and holds none
// but a session advisory lock, so that hop ended after it was read) is
// dropped, but for an advisory root; a root with no activity row (a
// prepared transaction, or a session gone since) is dropped.
var lockChainQuery = `/* pg_sage analyzer */
WITH RECURSIVE lock_chain AS (
    SELECT w.pid AS blocked_pid, b.pid AS blocker_pid, 1 AS depth,
           ARRAY[w.pid, b.pid] AS chain, w.strong,w.started,w.rel,w.mode,w.advisory
    FROM (SELECT l.pid,min(l.waitstart) AS started,
              min(l.relation::bigint)::oid AS rel,min(l.mode) AS mode,
              bool_and(l.locktype='advisory') AS advisory, bool_or(l.locktype = 'relation' AND l.mode IN (
              'ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'
          )) AS strong FROM pg_locks l
          LEFT JOIN LATERAL pg_stat_get_activity(l.pid) AS s ON true
          WHERE NOT l.granted
            AND COALESCE(l.database, 0) IN (0, ` + currentDatabaseOID + `)
            AND COALESCE(s.datid, 0) IN (0, ` + currentDatabaseOID + `)
          GROUP BY l.pid) w
    CROSS JOIN LATERAL unnest(pg_blocking_pids(w.pid)) AS b(pid)
    UNION ALL
    SELECT lc.blocked_pid, u.pid, lc.depth + 1, lc.chain || u.pid, lc.strong,
           lc.started,lc.rel,lc.mode,lc.advisory
    FROM lock_chain lc
    CROSS JOIN LATERAL unnest(pg_blocking_pids(lc.blocker_pid)) AS u(pid)
    WHERE u.pid <> ALL (lc.chain) AND lc.depth < 10
),
live AS (
    SELECT array_agg(DISTINCT p.pid) AS pids, pg_stat_clear_snapshot() AS fresh
    FROM lock_chain lc CROSS JOIN LATERAL unnest(lc.chain) AS p(pid)
    WHERE p.pid <> 0
),
activity AS (
    SELECT a.pid, a.datid, a.application_name, a.backend_type, a.state, a.query,
           a.wait_event_type, a.wait_event, a.query_start, a.backend_start, a.query_id,a.usesysid,a.xact_start,a.state_change
    FROM live
    CROSS JOIN LATERAL unnest(live.pids) AS p(pid)
    CROSS JOIN LATERAL pg_stat_get_activity(p.pid) AS a
),
idle AS (
    SELECT COALESCE(array_agg(a.pid) FILTER (WHERE a.state = 'idle'
               AND a.backend_type = 'client backend'), '{}') AS pids,
           COALESCE(array_agg(a.pid) FILTER (WHERE a.wait_event = 'advisory'), '{}')
               AS on_advisory
    FROM activity a
),
waiting AS (
    SELECT lc.*, COALESCE(lc.started,clock_timestamp()) AS blocked_since
    FROM lock_chain lc
    JOIN activity sa ON sa.pid = lc.blocked_pid
    CROSS JOIN idle
    WHERE sa.wait_event_type = 'Lock'
      AND sa.datid = ` + currentDatabaseOID + `
      AND ` + selfmonitor.ActivityExclusionSQL("sa") + `
      AND NOT EXISTS (SELECT 1 FROM generate_subscripts(lc.chain, 1) AS i
          WHERE i > 1 AND lc.chain[i] = ANY (idle.pids)
            AND (i < cardinality(lc.chain) OR lc.chain[i - 1] <> ALL (idle.on_advisory)))
),
root_blockers AS (
    SELECT DISTINCT blocker_pid AS root_pid
    FROM waiting
    WHERE blocker_pid NOT IN (SELECT blocked_pid FROM waiting)
)
SELECT
    rb.root_pid                        AS root_blocker_pid,
    sa.query                           AS root_blocker_query,
    sa.state                           AS root_blocker_state,
    sa.query_start                     AS root_blocker_since,
    sa.application_name                AS root_blocker_app,
    sa.wait_event_type                 AS root_blocker_wait_type,
    sa.backend_start                   AS root_blocker_backend_start,
    sa.query_id                        AS root_blocker_query_id,
    max(lc.depth)                      AS chain_depth,
    array_agg(DISTINCT lc.blocked_pid) AS blocked_pids,
    count(DISTINCT lc.blocked_pid)     AS total_blocked,
    -- chain[1] waits directly on chain[2]: every member's depth-1 edge.
    array_agg(DISTINCT ARRAY[lc.chain[1], lc.chain[2]]) AS direct_edges,
    min(lc.blocked_since)              AS oldest_wait_since,
    COALESCE(min(lc.blocked_pid) FILTER (WHERE lc.strong), 0) AS strong_wait_pid,
    CASE WHEN count(DISTINCT lc.rel)=1 THEN
      COALESCE(pg_catalog.pg_partition_root(min(lc.rel::bigint)::oid::regclass),
        min(lc.rel::bigint)::oid::regclass)::text
    ELSE '' END AS waited_relation,
    min(lc.mode), bool_and(lc.advisory),
    bool_or(sa.backend_type IS DISTINCT FROM 'client backend' OR
       COALESCE((SELECT r.rolsuper FROM pg_catalog.pg_roles r WHERE r.oid=sa.usesysid),true)),
    min(sa.state_change),min(sa.xact_start),
    COALESCE(min(lc.blocked_pid) FILTER (WHERE lc.depth=1),0),
    (array_agg(wa.backend_start ORDER BY lc.blocked_pid) FILTER (WHERE lc.depth=1))[1],
    bool_or(COALESCE(pg_has_role(sa.usesysid,'USAGE'),false)
      OR pg_has_role('pg_signal_backend','USAGE'))
FROM root_blockers rb
JOIN waiting lc ON lc.blocker_pid = rb.root_pid
    OR (rb.root_pid = ANY(lc.chain) AND lc.blocked_pid != rb.root_pid)
JOIN activity sa ON sa.pid = rb.root_pid
JOIN activity wa ON wa.pid = lc.blocked_pid
GROUP BY rb.root_pid, sa.query, sa.state, sa.query_start,
         sa.application_name, sa.wait_event_type,
         sa.backend_start, sa.query_id
ORDER BY total_blocked DESC`

// Gate the recursive graph on a database-local waiter. The graph
// resolves the waiter identity again after observing the live locks.
var lockGateSQL = `/* pg_sage analyzer */ SELECT EXISTS (
 SELECT FROM pg_catalog.pg_stat_activity a
 WHERE a.datname=current_database() AND a.wait_event_type='Lock'
 AND ` + selfmonitor.ActivityExclusionSQL("a") + `)`

// DetectLockChains queries PostgreSQL for cascading lock waits and returns
// a LockChain per root blocker. It is called directly from the analyzer
// loop (not via AllRules) because it requires a live DB connection.
func DetectLockChains(
	ctx context.Context,
	pool *pgxpool.Pool,
	cfg *config.Config,
) ([]LockChain, error) {
	if !cfg.Analyzer.LockChain.Enabled {
		return nil, nil
	}

	queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var waiting bool
	if err := pool.QueryRow(queryCtx, lockGateSQL).Scan(&waiting); err != nil {
		return nil, fmt.Errorf("check current lock waiters: %w", err)
	}
	if !waiting {
		return nil, nil
	}
	rows, err := pool.Query(queryCtx, lockChainQuery)
	if err != nil {
		return nil, fmt.Errorf("lock chain query: %w", err)
	}
	defer rows.Close()

	var chains []LockChain
	for rows.Next() {
		c, err := scanLockChain(rows)
		if err != nil {
			return nil, err
		}
		if c.LockedRelation != "" {
			c.LockedRelations = []string{c.LockedRelation}
			c.TotalRelations = 1
		}
		chains = append(chains, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate lock chains: %w", err)
	}
	return chains, nil
}

// lockChainRow is one lockChainQuery row before it becomes a LockChain.
type lockChainRow struct {
	stateChange, xactStart, waiterStart *time.Time
	c                                   LockChain
	blockedPIDs32                       []int32
	edges                               [][]int32
	rootQuery                           *string
	rootState                           *string
	rootSince                           *time.Time
	rootApp                             *string
	waitType                            *string
	backendStart                        *time.Time
	queryID                             *int64
	oldestWait                          *time.Time
}

func scanLockChain(rows interface{ Scan(...any) error }) (LockChain, error) {
	var r lockChainRow
	if err := rows.Scan(
		&r.c.RootBlockerPID, &r.rootQuery, &r.rootState, &r.rootSince, &r.rootApp,
		&r.waitType, &r.backendStart, &r.queryID,
		&r.c.ChainDepth, &r.blockedPIDs32, &r.c.TotalBlocked,
		&r.edges, &r.oldestWait, &r.c.StrongWaitPID,
		&r.c.LockedRelation, &r.c.BlockerMode, &r.c.OnlyAdvisory, &r.c.Protected,
		&r.stateChange, &r.xactStart, &r.c.WaiterPID, &r.waiterStart, &r.c.MaySignal,
	); err != nil {
		return r.c, fmt.Errorf("scan lock chain row: %w", err)
	}
	return r.chain(), nil
}

func (r lockChainRow) chain() LockChain {
	c, rootQuery, rootState, rootSince := r.c, r.rootQuery, r.rootState, r.rootSince
	rootApp, backendStart, queryID := r.rootApp, r.backendStart, r.queryID
	if r.stateChange != nil {
		c.StateChange = *r.stateChange
	}
	if r.xactStart != nil {
		c.TransactionStart = *r.xactStart
	}
	if r.waiterStart != nil {
		c.WaiterStart = *r.waiterStart
	}
	if rootQuery != nil {
		c.RootBlockerQuery = *rootQuery
	}
	if rootState != nil {
		c.RootBlockerState = *rootState
	}
	if rootSince != nil {
		c.RootBlockerSince = *rootSince
	}
	if rootApp != nil {
		c.RootBlockerApp = *rootApp
	}
	if backendStart != nil {
		c.RootBlockerBackendStart = *backendStart
	}
	if queryID != nil {
		c.RootBlockerQueryID = *queryID
	}
	c.BlockedPIDs = make([]int, len(r.blockedPIDs32))
	for i, pid := range r.blockedPIDs32 {
		c.BlockedPIDs[i] = int(pid)
	}
	c.DirectWaiters = directWaiters(r.edges)
	if r.oldestWait != nil {
		c.OldestWaitSince = *r.oldestWait
	}
	return c
}

// directWaiters counts the distinct sessions waiting directly on each pid
// from [blocked, blocker] edges; an edge of another arity is ignored.
func directWaiters(edges [][]int32) map[int]int {
	out := make(map[int]int)
	seen := make(map[[2]int32]bool, len(edges))
	for _, e := range edges {
		if len(e) != 2 {
			continue
		}
		key := [2]int32{e[0], e[1]}
		if seen[key] {
			continue
		}
		seen[key] = true
		out[int(e[1])]++
	}
	return out
}

// truncateQuery shortens a query string to maxLen, appending "..." if cut.
func truncateQuery(q string, maxLen int) string {
	if len(q) <= maxLen {
		return q
	}
	return q[:maxLen] + "..."
}

func lockChainFindingsAt(
	chains []LockChain, lcCfg config.LockChainConfig, ownPID int, now time.Time,
) []Finding {
	var findings []Finding
	for _, c := range chains {
		safe := c.Protected || isSafeProcess(
			c.RootBlockerApp, c.RootBlockerPID,
			ownPID, lcCfg.SafePatterns,
		)

		// Only use legacy count thresholds on archived chains without waitstart.
		if c.OnlyAdvisory {
			continue
		}
		if !c.OldestWaitSince.IsZero() {
			if !trouble.Alert(now.Sub(c.OldestWaitSince), c.TotalBlocked, c.StrongWaitPID) {
				continue
			}
		} else if c.TotalBlocked < lcCfg.MinBlockedThreshold && !safe {
			continue
		}

		// Safe processes always emit INFO with no remediation SQL.
		if safe {
			c.Protected = true
			findings = append(findings, buildSafeFinding(c))
			continue
		}

		findings = append(findings, buildActionableFinding(c, lcCfg))
	}
	return findings
}

// buildSafeFinding creates an informational finding for a safe-process
// root blocker (pg_sage itself, replication, patroni, etc.).
func buildSafeFinding(c LockChain) Finding {
	return Finding{
		Category:         "lock_chain",
		Severity:         "info",
		ObjectType:       "lock",
		ObjectIdentifier: fmt.Sprintf("pid:%d", c.RootBlockerPID),
		Title: fmt.Sprintf(
			"Lock chain: safe process PID %d (%s) blocking %d sessions",
			c.RootBlockerPID, c.RootBlockerApp, c.TotalBlocked,
		),
		Detail:         lockChainDetail(c),
		Recommendation: "Safe process identified as root blocker; no action taken.",
	}
}

// buildActionableFinding creates a warning/critical finding with optional
// pg_terminate_backend or pg_cancel_backend SQL.
func buildActionableFinding(c LockChain, lcCfg config.LockChainConfig) Finding {
	severity := "warning"
	if !c.OldestWaitSince.IsZero() || c.TotalBlocked >= lcCfg.CriticalBlockedThreshold {
		severity = "critical"
	}

	f := Finding{
		Category:         "lock_chain",
		Severity:         severity,
		ObjectType:       "lock",
		ObjectIdentifier: fmt.Sprintf("pid:%d", c.RootBlockerPID),
		Title: fmt.Sprintf("Lock chain: PID %d blocking %d sessions (depth %d)",
			c.RootBlockerPID, c.TotalBlocked, c.ChainDepth),
		Detail: lockChainDetail(c),
	}

	blockedDuration := time.Since(c.RootBlockerSince)

	switch {
	case c.RootBlockerState == "idle in transaction" &&
		blockedDuration >= time.Duration(lcCfg.IdleInTxTerminateMinutes)*time.Minute:
		f.Recommendation = fmt.Sprintf(
			"Root blocker is idle in transaction for %s; terminate.",
			blockedDuration.Truncate(time.Second),
		)
		f.RecommendedSQL = fmt.Sprintf("SELECT pg_terminate_backend(%d);", c.RootBlockerPID)
		f.RollbackSQL = "" // termination is not rollback-able
		f.ActionRisk = "moderate"

	case c.RootBlockerState == "active" &&
		blockedDuration >= time.Duration(lcCfg.ActiveQueryCancelMinutes)*time.Minute:
		f.Recommendation = fmt.Sprintf(
			"Root blocker active query running for %s; cancel.",
			blockedDuration.Truncate(time.Second),
		)
		f.RecommendedSQL = fmt.Sprintf("SELECT pg_cancel_backend(%d);", c.RootBlockerPID)
		f.RollbackSQL = "" // cancellation is not rollback-able
		f.ActionRisk = "safe"

	default:
		f.Recommendation = fmt.Sprintf(
			"Root blocker PID %d in state '%s' for %s; monitoring.",
			c.RootBlockerPID, c.RootBlockerState,
			blockedDuration.Truncate(time.Second),
		)
	}

	return f
}
