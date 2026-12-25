package collector

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/backendguard"
)

type LongWork struct {
	PID, Seconds int
	QueryID      int64
	Started      time.Time
	App          string
}

// The result contains neither statement text nor values. The guarded
// anti-join calls pg_blocking_pids only for actual waiters in this database.
const longWorkSQL = sageTag + `
 WITH candidates AS MATERIALIZED (
 SELECT a.pid,a.query_id,a.query_start,a.application_name
 FROM pg_catalog.pg_stat_activity a` + backendguard.TerminateJoin + `
 WHERE a.state='active' AND a.pid<>pg_backend_pid()
 AND a.query_start<=now()-interval '1 minute'
 AND a.wait_event_type IS DISTINCT FROM 'Lock'
 AND a.wait_event IS DISTINCT FROM 'SyncRep'
 AND a.query !~* '^\s*(CREATE\s+(UNIQUE\s+)?(INDEX|MATERIALIZED\s+VIEW)|REFRESH|VACUUM|REINDEX|CLUSTER|COPY)\M'
 ` + backendguard.ProtectedPredicate + backendguard.TerminatePredicate + `
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_stat_progress_create_index p WHERE p.pid=a.pid)
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_stat_progress_vacuum p WHERE p.pid=a.pid)
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_stat_progress_cluster p WHERE p.pid=a.pid)
 AND NOT EXISTS(SELECT 1 FROM pg_catalog.pg_stat_progress_copy p WHERE p.pid=a.pid)
 ), blockers AS MATERIALIZED (
 SELECT unnest(pg_catalog.pg_blocking_pids(pid)) AS pid
 FROM pg_catalog.pg_stat_activity WHERE datname=current_database()
 AND wait_event_type='Lock' AND EXISTS(SELECT 1 FROM candidates))
 SELECT c.pid,c.query_start,c.application_name,coalesce(c.query_id,0),
 floor(extract(epoch FROM (now()-c.query_start)))::int
 FROM candidates c WHERE NOT EXISTS(SELECT 1 FROM blockers b WHERE b.pid=c.pid)
 ORDER BY c.query_start,c.pid LIMIT 101`

func (c *Collector) readLongWork(ctx context.Context, s *SystemStats) {
	rows, err := c.catalogQuery(ctx, longWorkSQL)
	if err != nil {
		c.logFn("WARN", "collector: long-running work unavailable: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var w LongWork
		if err := rows.Scan(&w.PID, &w.Started, &w.App, &w.QueryID, &w.Seconds); err != nil {
			c.logFn("WARN", "collector: cannot read long work: %v", err)
			return
		}
		s.LongWork = append(s.LongWork, w)
	}
	if err := rows.Err(); err != nil {
		c.logFn("WARN", "collector: incomplete list of long work: %v", err)
		return
	}
	s.LongWorkKnown = len(s.LongWork) <= 100
}
