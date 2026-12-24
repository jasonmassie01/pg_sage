package analyzer

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/backendguard"
)

type lockOffer struct {
	pid            int
	backend, start time.Time
	queryID        int64
	app, query     string
	w              backendguard.LockWitness
}

// A root and its waiting change are different backends. A tracked change
// alone does not prove an ALTER still waits or that anyone waits behind it.
func lockOfferTarget(f Finding) (int, string) {
	if f.Category != "lock_chain" {
		return 0, ""
	}
	if change, _ := f.Detail["queued_ddl_pid"].(int); change > 0 {
		if n, _ := f.Detail["queued_ddl_waiters"].(int); n > 0 {
			return change, "cancel"
		}
		return 0, ""
	}
	if _, ok := f.Detail["idle_block"].(backendguard.IdleBlock); ok {
		pid, _ := f.Detail["root_blocker_pid"].(int)
		return pid, "terminate"
	}
	return 0, ""
}

const lockOfferSQL = `/* pg_sage analyzer */
SELECT a.backend_start,a.query_start,a.application_name,left(a.query,200),
 COALESCE(a.query_id,0),a.usesysid,r.rolname,a.datid,
 w.pid,w.backend_start,w.query_start,l.waitstart,d.relation,d.waitstart
 FROM pg_catalog.pg_stat_activity a` + backendguard.TerminateJoin + `
 JOIN pg_catalog.pg_stat_activity w ON w.datid=a.datid AND w.wait_event_type='Lock'
 JOIN pg_catalog.pg_locks l ON l.pid=w.pid AND NOT l.granted AND l.locktype<>'advisory'
 LEFT JOIN pg_catalog.pg_locks d ON d.pid=a.pid AND NOT d.granted
 AND d.locktype='relation' AND d.mode='AccessExclusiveLock'
 WHERE a.pid=$1 AND a.pid<>pg_catalog.pg_backend_pid()
 AND w.backend_type='client backend' AND w.application_name NOT ILIKE '%pg_sage%'
 AND a.pid=ANY(pg_catalog.pg_blocking_pids(w.pid))
 AND ((a.pid=$2 AND a.backend_start=$3 AND a.state='idle in transaction' AND w.pid=$4)
 OR (a.pid<>$2 AND a.state='active' AND a.wait_event_type='Lock' AND d.relation IS NOT NULL
 AND a.query ~* '^\s*ALTER\s+TABLE\s+' AND $2=ANY(pg_catalog.pg_blocking_pids(a.pid))
 AND EXISTS(SELECT FROM pg_catalog.pg_stat_activity reader
 WHERE reader.pid=$2 AND reader.backend_start=$3 AND reader.datid=a.datid)))
 ` + backendguard.TerminatePredicate + backendguard.ProtectedPredicate + `
 ORDER BY l.waitstart,w.pid LIMIT 1`

// A failed or racing second read leaves the explanation visible. It must
// never make an unbound PID actionable. Execution proves the edge again.
func reviewLockOffers(ctx context.Context, pool *pgxpool.Pool, fs []Finding, patterns []string) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for j := range fs {
		f := &fs[j]
		pid, op := lockOfferTarget(*f)
		if pid <= 0 {
			continue
		}
		f.RecommendedSQL, f.ActionRisk = "", ""
		root, _ := f.Detail["root_blocker_pid"].(int)
		backend, _ := f.Detail["backend_start"].(time.Time)
		idle, _ := f.Detail["idle_block"].(backendguard.IdleBlock)
		started, _ := f.Detail["query_start"].(time.Time)
		o := lockOffer{pid: pid}
		w := &o.w
		var relation *uint32
		var since *time.Time
		err := pool.QueryRow(ctx, lockOfferSQL, pid, root, backend, idle.WaiterPID).Scan(
			&o.backend, &o.start, &o.app, &o.query, &o.queryID, &w.RoleID, &w.Role, &w.DatabaseID,
			&w.WaiterPID, &w.WaiterStart, &w.WaiterQuery, &w.WaitSince, &relation, &since)
		if err != nil || isSafeProcess(o.app, pid, 0, patterns) {
			continue
		}
		if op == "cancel" && relation != nil && since != nil {
			w.ReaderPID, w.ReaderStart, w.Relation, w.LockSince = root, backend, *relation, *since
		} else if op == "terminate" && (!idle.WaiterStart.Equal(w.WaiterStart) ||
			!o.start.Equal(started)) {
			continue
		}
		if w.Valid(pid, op) {
			o.bind(f, op)
		}
	}
}

func (o lockOffer) bind(f *Finding, op string) {
	f.Detail["pid"], f.Detail["backend_start"] = o.pid, o.backend
	f.Detail["app_name"], f.Detail["query"] = o.app, o.query
	f.Detail["query_start"], f.Detail["query_id"] = o.start, o.queryID
	f.Detail["lock_witness"] = o.w
	f.RecommendedSQL = fmt.Sprintf("SELECT pg_%s_backend(%d);", op, o.pid)
	f.ActionRisk = "high"
	if op == "cancel" {
		f.ActionRisk = "moderate"
		f.Recommendation = "Cancel the waiting change. Leave the reader running."
	}
}
