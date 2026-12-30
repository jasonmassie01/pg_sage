package rca

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

// A logical slot may pin its restart position even as its consumer advances.
// Never copy statement text or count an idle session as running a query.
const backlogSQL = `/* pg_sage */ WITH work AS (
 SELECT a.pid, (extract(epoch FROM a.query_start)*1000000)::bigint AS started,
        floor(extract(epoch FROM now()-a.query_start))::int AS seconds
 FROM pg_catalog.pg_stat_activity a
 WHERE a.datname = current_database() AND a.backend_type = 'client backend'
   AND a.state = 'active' AND a.pid <> pg_backend_pid()
   AND a.query_start <= now() - interval '1 minute'
   AND (a.wait_event_type IS NULL OR a.wait_event_type = 'IO')
   AND a.application_name !~* '(pg_sage|pg_dump|pg_basebackup|pg_restore|patroni)'
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_progress_copy p WHERE p.pid = a.pid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_progress_create_index p WHERE p.pid = a.pid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_progress_vacuum p WHERE p.pid = a.pid)
   AND NOT EXISTS (SELECT FROM pg_catalog.pg_stat_progress_cluster p WHERE p.pid = a.pid)
 ORDER BY a.query_start, a.pid LIMIT 101
), backlog AS (
 SELECT s.slot_name::text AS slot,
   CASE WHEN s.wal_status NOT IN ('lost','unreserved') THEN
     coalesce(s.confirmed_flush_lsn, r.flush_lsn,
       CASE WHEN NOT s.active THEN s.restart_lsn END)::text END AS pos,
   pg_wal_lsn_diff(pg_current_wal_lsn(), s.restart_lsn)::bigint AS retained
 FROM pg_catalog.pg_replication_slots s
 LEFT JOIN pg_catalog.pg_stat_replication r ON r.pid = s.active_pid
 WHERE $1::bool AND NOT pg_is_in_recovery() AND NOT s.temporary
 ORDER BY s.slot_name LIMIT 101
)
SELECT CASE WHEN EXISTS (SELECT FROM pg_catalog.pg_stat_activity
 WHERE datname = current_database() AND backend_type = 'client backend' AND state IS NULL)
 THEN -1 ELSE 0 END, 0::bigint, 0, '', '', CASE WHEN $1 AND NOT pg_is_in_recovery()
 THEN 0::bigint ELSE -1::bigint END
UNION ALL SELECT pid, started, seconds, '', '', 0 FROM work
UNION ALL SELECT 0, 0, 0, slot, coalesce(pos,''), coalesce(retained,-1) FROM backlog`

type backlogSample struct {
	pid, seconds      int
	slot, position    string
	started, retained int64
	unknown           bool
	at                time.Time
}

// BacklogWatch belongs to one database's polling loop.
type BacklogWatch struct {
	previous map[string]backlogSample
	Snapshot *collector.Snapshot
	Config   *config.Config
}

// Match both the backend and statement start. Cached work supplies the history,
// never the current age. In configured operation a missing snapshot leaves
// application exclusions unknown. A missing mean on a matched row is different.
// LongWorkDue still applies the normal two-hour fallback to that row.
func (w *BacklogWatch) due(row backlogSample, now time.Time) bool {
	s := w.Snapshot
	if s == nil {
		return w.Config == nil && row.seconds >= 7200
	}
	if !s.System.LongWorkKnown || s.CollectedAt.After(now) || now.Sub(s.CollectedAt) > 2*time.Minute {
		return false
	}
	for _, task := range s.System.LongWork {
		if task.PID == row.pid && task.Started.UnixMicro() == row.started {
			task.Seconds = row.seconds
			return analyzer.LongWorkDue(s, w.Config, task)
		}
	}
	return false
}

func (w *BacklogWatch) observe(s backlogSample, now time.Time) (MeasuredProblem, MeasuredProblem) {
	q := MeasuredProblem{Signal: "long_query", Subject: fmt.Sprintf("query:%d:%d", s.pid, s.started),
		At: now, Title: fmt.Sprintf("Process %d has run one query for %d seconds.", s.pid, s.seconds),
		ClearAfter: time.Minute, Recovery: "This query has been absent from long work for a minute."}
	slot := MeasuredProblem{Signal: "slot_stalled", Subject: "slot:" + s.slot, At: now,
		Title: fmt.Sprintf("Slot %q has not advanced and retains %d MiB of WAL.",
			s.slot, s.retained>>20),
		ClearAfter: time.Minute, Recovery: "No growing slot backlog was seen for a minute."}
	prev := w.previous[s.slot]
	elapsed := now.Sub(prev.at)
	if s.unknown || now.IsZero() || elapsed <= 0 {
		delete(w.previous, s.slot)
		return q, slot
	}
	q.Known = s.pid == 0 && s.seconds == 0 || s.pid > 0 && s.seconds > 0
	q.Active = q.Known && s.pid > 0 && w.due(s, now)
	if s.slot != "" {
		if w.previous == nil {
			w.previous = make(map[string]backlogSample)
		}
		s.at = now
		w.previous[s.slot] = s
	}
	switch {
	case s.retained < 0 || s.slot != "" && s.position == "":
		return q, slot
	case s.retained < 1<<30:
		slot.Known = true
	case s.slot != "" && prev.position != "" && elapsed >= 10*time.Second &&
		elapsed <= 30*time.Second:
		slot.Known = prev.position != s.position || s.retained != prev.retained
		slot.Active = prev.position == s.position && s.retained > prev.retained
	}
	return q, slot
}

// BacklogBatch pairs the default observation for absent subjects with
// individual measurements. Missing data must never count as a clean poll.
type BacklogBatch struct {
	MeasuredProblem
	bySubject map[string]MeasuredProblem
}

func (b *BacklogBatch) add(m MeasuredProblem) {
	if b.bySubject == nil {
		b.bySubject = make(map[string]MeasuredProblem)
	}
	b.bySubject[m.Subject] = m
	if m.Active {
		b.Active = true
	}
}

// Changes keeps unrelated statements and slots separate. Report quiet
// subjects only while they have an incident to resolve.
func (b BacklogBatch) Changes(open []Incident) []MeasuredProblem {
	var out []MeasuredProblem
	for _, m := range b.bySubject {
		if m.Active {
			out = append(out, m)
		}
	}
	for _, inc := range open {
		if !containsSignal(inc.SignalIDs, b.Signal) || len(inc.AffectedObjects) != 1 {
			continue
		}
		key := inc.AffectedObjects[0]
		m, ok := b.bySubject[key]
		if !ok {
			m = b.MeasuredProblem
			m.Subject, m.Active = key, false
		}
		if !m.Active {
			out = append(out, m)
		}
	}
	return out
}

func (w *BacklogWatch) Check(ctx context.Context, pool *pgxpool.Pool, owner bool) (
	BacklogBatch, BacklogBatch, error,
) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := readBacklog(ctx, pool, owner)
	now := time.Now().UTC()
	if err != nil {
		w.previous = nil
		rows = []backlogSample{{unknown: true}}
		err = fmt.Errorf("read active queries and slot progress: %w", err)
	}
	q, slots := w.group(rows, now)
	return q, slots, err
}

func readBacklog(ctx context.Context, pool *pgxpool.Pool, owner bool) ([]backlogSample, error) {
	if pool == nil {
		return nil, errors.New("missing pool for backlog sample")
	}
	rows, err := pool.Query(ctx, backlogSQL, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var samples []backlogSample
	for rows.Next() {
		var s backlogSample
		if err := rows.Scan(&s.pid, &s.started, &s.seconds, &s.slot, &s.position,
			&s.retained); err != nil {
			return nil, err
		}
		samples = append(samples, s)
	}
	return samples, rows.Err()
}

func (w *BacklogWatch) group(rows []backlogSample, now time.Time) (BacklogBatch, BacklogBatch) {
	var queries, slots BacklogBatch
	for _, row := range rows {
		q, slot := w.observe(row, now)
		switch {
		case row.pid > 0:
			// Losing history cannot prove a still-present statement has finished.
			q.Known = q.Active
			queries.add(q)
		case row.slot != "":
			slots.add(slot)
		default:
			q.Active = queries.Active
			slot.Active = slots.Active
			queries.MeasuredProblem = q
			slots.MeasuredProblem = slot
		}
	}
	for key, prev := range w.previous {
		if !prev.at.Equal(now) {
			delete(w.previous, key)
		}
	}
	// LIMIT 101 bounds memory. Absence from a truncated list proves nothing.
	queries.Known = queries.Known && len(queries.bySubject) <= 100
	slots.Known = slots.Known && len(slots.bySubject) <= 100
	return queries, slots
}

// RecordBacklog publishes one bounded batch, including retry work left by
// the preceding poll. It does not make an extra write on a quiet server.
func (e *Engine) RecordBacklog(ctx context.Context, pool *pgxpool.Pool, q, slots BacklogBatch,
	owner bool) error {
	if err := e.Hydrate(ctx, pool); err != nil {
		return err
	}
	open := e.ActiveIncidents()
	changes := q.Changes(open)
	if owner && e.ClusterOwner() {
		changes = append(changes, slots.Changes(open)...)
	}
	dirty := e.HasPending()
	for _, m := range changes {
		dirty = e.observeMeasured(m) || dirty
	}
	if !dirty && len(changes) == 0 {
		return nil
	}
	return e.PersistIncidents(ctx, pool)
}
