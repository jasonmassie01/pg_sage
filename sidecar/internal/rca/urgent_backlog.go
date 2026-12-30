package rca

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Keep only the oldest client statement and the largest WAL backlog.
// A logical slot may pin its restart position even as its consumer advances.
// Never copy statement text or count an idle session as running a query.
const backlogSQL = `/* pg_sage */ WITH work AS (
 SELECT a.pid, floor(extract(epoch FROM now()-a.query_start))::int AS seconds
 FROM pg_catalog.pg_stat_activity a
 WHERE a.datname = current_database() AND a.backend_type = 'client backend'
   AND a.state = 'active' AND a.pid <> pg_backend_pid()
   AND a.query_start <= now() - interval '2 hours'
   AND (a.wait_event_type IS NULL OR a.wait_event_type = 'IO')
   AND a.application_name !~* '(pg_sage|pg_dump|pg_basebackup|patroni)'
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_progress_copy p WHERE p.pid = a.pid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_progress_create_index p WHERE p.pid = a.pid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_progress_vacuum p WHERE p.pid = a.pid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_progress_cluster p WHERE p.pid = a.pid)
 ORDER BY a.query_start, a.pid LIMIT 1
), backlog AS (
 SELECT s.slot_name, coalesce(s.confirmed_flush_lsn, r.flush_lsn,
   CASE WHEN NOT s.active THEN s.restart_lsn END)::text AS pos,
   pg_wal_lsn_diff(pg_current_wal_lsn(), s.restart_lsn)::bigint AS retained
 FROM pg_catalog.pg_replication_slots s
 LEFT JOIN pg_catalog.pg_stat_replication r ON r.pid = s.active_pid
 WHERE $1::bool AND NOT pg_is_in_recovery() AND NOT s.temporary
   AND s.wal_status IN ('reserved','extended') AND s.restart_lsn IS NOT NULL
 ORDER BY s.restart_lsn, s.slot_name LIMIT 1
)
SELECT coalesce(pid, CASE WHEN EXISTS (SELECT FROM pg_catalog.pg_stat_activity
 WHERE datname = current_database() AND backend_type = 'client backend' AND state IS NULL)
 THEN -1 ELSE 0 END), coalesce(seconds,0), coalesce(slot_name::text,''),
       coalesce(pos,''), coalesce(retained,0)
FROM (VALUES(1)) AS one(n) LEFT JOIN work ON true LEFT JOIN backlog ON true`

type backlogSample struct {
	pid, seconds   int
	slot, position string
	retained       int64
	unknown        bool
}

// BacklogWatch belongs to one database's polling loop.
type BacklogWatch struct {
	last backlogSample
	at   time.Time
}

func (w *BacklogWatch) Check(ctx context.Context, pool *pgxpool.Pool, owner bool) (
	MeasuredProblem, MeasuredProblem, error,
) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var s backlogSample
	var err error
	if pool == nil {
		err = errors.New("missing pool for backlog sample")
	} else {
		err = pool.QueryRow(ctx, backlogSQL, owner).Scan(&s.pid, &s.seconds,
			&s.slot, &s.position, &s.retained)
	}
	s.unknown = err != nil
	q, slot := w.observe(s, time.Now().UTC())
	if !owner {
		slot.Known = false
	}
	if err != nil {
		return q, slot, fmt.Errorf("read active queries and slot progress: %w", err)
	}
	return q, slot, nil
}

func (w *BacklogWatch) observe(s backlogSample, now time.Time) (MeasuredProblem, MeasuredProblem) {
	q := MeasuredProblem{Signal: "long_query", Subject: "active_work", At: now,
		Title:      fmt.Sprintf("Process %d has run one query for %d seconds.", s.pid, s.seconds),
		ClearAfter: time.Minute, Recovery: "No query met the long-running threshold for a minute."}
	slot := MeasuredProblem{Signal: "slot_stalled", Subject: "retained_wal", At: now,
		Title: fmt.Sprintf("Slot %q has not advanced and retains %d MiB of WAL.",
			s.slot, s.retained>>20),
		ClearAfter: time.Minute, Recovery: "No growing slot backlog was seen for a minute."}
	prev, elapsed := w.last, now.Sub(w.at)
	w.last, w.at = s, now
	if s.unknown || now.IsZero() || elapsed <= 0 {
		w.last = backlogSample{}
		return q, slot
	}
	q.Known = s.pid == 0 && s.seconds == 0 || s.pid > 0 && s.seconds > 0
	q.Active = q.Known && s.pid > 0 && s.seconds >= 7200
	switch {
	case s.retained < 0:
	case s.retained < 1<<30:
		slot.Known = true
	case s.slot != "" && s.position != "" && prev.slot == s.slot && prev.position != "" &&
		elapsed >= 10*time.Second && elapsed <= 30*time.Second && !prev.unknown:
		slot.Known = prev.position != s.position || s.retained != prev.retained
		slot.Active = prev.position == s.position && s.retained > prev.retained
	}
	return q, slot
}
