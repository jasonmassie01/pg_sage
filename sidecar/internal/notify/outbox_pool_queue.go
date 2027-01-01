package notify

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func insertEntry(ctx context.Context, db execer, e OutboxEntry) error {
	if _, err := db.Exec(ctx, `/* pg_sage */ INSERT INTO sage.notification_outbox
		(database, dedup_key, channel_id, event, payload, next_attempt_at, attempts, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		e.Database, e.DedupKey, e.ChannelID, e.Event, string(e.Payload),
		e.NextAttemptAt, e.Attempts, e.insertStatus()); err != nil {
		return fmt.Errorf("queue %s notification for channel %d: %w", e.Event, e.ChannelID, err)
	}
	return nil
}

// Enqueue queues an entry that keeps no alert state.
func (s *PoolStore) Enqueue(ctx context.Context, e OutboxEntry) error {
	if s.pool == nil {
		return fmt.Errorf("queue notification: notification pool is nil")
	}
	qctx, cancel := s.withTimeout(ctx)
	defer cancel()
	return insertEntry(qctx, s.pool, e)
}

// Keep closures and live leases first in FIFO order. A different opening's
// transport retry can arrive after a return, so order pending subscription
// triggers by release time before breaking ties with their original IDs.
// A quiet closure can arrive while a page is leased. Only a pending page
// due now advances an unattempted closure on its own route.
const claimDueSQL = `/* pg_sage */ UPDATE sage.notification_outbox o
		SET status = 'sending', claimed_until = $1::timestamptz + $3::interval,
		    next_attempt_at = LEAST(o.next_attempt_at, $1)
		WHERE o.id IN (
		    SELECT n.id FROM sage.notification_outbox n
		    LEFT JOIN LATERAL (
		        SELECT min(p.next_attempt_at) AS due FROM sage.notification_outbox p
		        WHERE n.status='pending' AND n.event='finding_resolved'
		          AND n.attempts=0 AND n.next_attempt_at>$1
		          AND p.database=n.database AND p.dedup_key=n.dedup_key
		          AND p.channel_id=n.channel_id AND p.status='pending' AND p.next_attempt_at<=$1
		          AND p.event='finding_opened' AND p.payload->'data' ? 'subscription_queued_at'
		          AND p.payload->>'severity'='critical'
		    ) page ON true
		     WHERE ((n.status = 'pending' AND LEAST(n.next_attempt_at, page.due) <= $1)
		        OR (n.status = 'sending' AND n.claimed_until <= $1))
		      AND NOT EXISTS (SELECT 1 FROM sage.notification_outbox prior
		        WHERE prior.channel_id=n.channel_id
		          AND prior.status IN ('pending','sending')
		          AND ((prior.database=n.database AND prior.dedup_key=n.dedup_key
		            AND (CASE WHEN prior.status='pending' AND prior.event='finding_opened'
		                      AND prior.payload->'data' ? 'subscription_queued_at'
		                      THEN prior.next_attempt_at ELSE '-infinity'::timestamptz END, prior.id)
		              < (CASE WHEN n.status='pending' AND n.event='finding_opened'
		                      AND n.payload->'data' ? 'subscription_queued_at'
		                      THEN n.next_attempt_at ELSE '-infinity'::timestamptz END, n.id))
		            OR (prior.id<n.id AND prior.event='summary'
		                AND n.event IN ('finding_resolved','incident_resolved'))))
		     ORDER BY LEAST(n.next_attempt_at, page.due), n.id
		     LIMIT $2
		     FOR UPDATE OF n SKIP LOCKED)
		RETURNING o.id, o.database, o.dedup_key, o.channel_id, o.event, o.payload,
		          o.attempts, o.next_attempt_at, COALESCE(o.last_error, ''), o.claimed_until`

// ClaimDue leases due entries with SKIP LOCKED, so sidecars sharing the
// control database never claim the same entry; an entry whose lease ran
// out (its claimer died) is due again.
func (s *PoolStore) ClaimDue(
	ctx context.Context, now time.Time, limit int,
) ([]OutboxEntry, error) {
	if s.pool == nil {
		return nil, fmt.Errorf("claim notifications: notification pool is nil")
	}
	qctx, cancel := s.withTimeout(ctx)
	defer cancel()
	rows, err := s.pool.Query(qctx, claimDueSQL, now, limit, outboxLease.String())
	if err != nil {
		return nil, fmt.Errorf("claim notifications: %w", err)
	}
	defer rows.Close()
	var out []OutboxEntry
	for rows.Next() {
		e := OutboxEntry{Status: "sending"}
		if err := rows.Scan(&e.ID, &e.Database, &e.DedupKey, &e.ChannelID, &e.Event,
			&e.Payload, &e.Attempts, &e.NextAttemptAt, &e.LastError, &e.claimedUntil); err != nil {
			return nil, fmt.Errorf("scan claimed notification: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim notifications: %w", err)
	}
	return out, nil
}

const finishAttemptSQL = `/* pg_sage */ UPDATE sage.notification_outbox
	SET status = $2, attempts = $3, next_attempt_at = $4,
	    last_error = NULLIF($5, ''), claimed_until = NULL
	WHERE id = $1`

// FinishAttempt records one attempt's outcome and releases the lease.
func (s *PoolStore) FinishAttempt(ctx context.Context, id int64, o AttemptOutcome) error {
	if s.pool == nil {
		return fmt.Errorf("finish notification %d: notification pool is nil", id)
	}
	qctx, cancel := s.withTimeout(ctx)
	defer cancel()
	// A delayed subscription receipt can arrive after a new lease cancelled
	// the entry. Reconcile that case under the channel lock. Never undo a send.
	const ordinary = finishAttemptSQL + ` AND (event <> 'finding_opened'
		OR NOT COALESCE(payload->'data' ? 'subscription_queued_at',false)
		OR (status='sending' AND $2<>'pending'))`
	tag, err := s.pool.Exec(qctx, ordinary, id, o.Status, o.Attempts, o.NextAttemptAt, o.LastError)
	if err != nil {
		return fmt.Errorf("finish notification %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return s.finishLateReceipt(qctx, id, o)
	}
	return nil
}

// DueReminders lists, oldest first, the open alert states last delivered
// at or before their severity's cutoff; severities without one are skipped.
func (s *PoolStore) DueReminders(
	ctx context.Context, cutoffs map[string]time.Time, limit int, after ...ReminderCursor,
) ([]NotifyState, error) {
	if s.pool == nil {
		return nil, fmt.Errorf("list due reminders: notification pool is nil")
	}
	if len(cutoffs) == 0 {
		return nil, nil
	}
	sevs := make([]string, 0, len(cutoffs))
	ats := make([]time.Time, 0, len(cutoffs))
	for sev, at := range cutoffs {
		sevs, ats = append(sevs, sev), append(ats, at)
	}
	qctx, cancel := s.withTimeout(ctx)
	defer cancel()
	const order = `last_sent_at, channel_id, database COLLATE "C", dedup_key COLLATE "C"`
	const due = `/* pg_sage */ SELECT ` + stateColumns + `
		FROM sage.notification_state
		JOIN unnest($1::text[], $2::timestamptz[]) AS c(sev, cutoff)
		  ON severity = c.sev AND last_sent_at <= c.cutoff
		WHERE open`
	args := []any{sevs, ats, limit}
	page := due
	if len(after) != 0 {
		c := after[0]
		page += " AND (" + order + ") > ($4,$5,$6,$7)"
		args = append(args, c.At, c.Key.ChannelID, c.Key.Database, c.Key.DedupKey)
	}
	rows, err := s.pool.Query(qctx, page+" ORDER BY "+order+" LIMIT $3", args...)
	if err != nil {
		return nil, fmt.Errorf("list due reminders: %w", err)
	}
	defer rows.Close()
	var out []NotifyState
	for rows.Next() {
		st, err := scanState(rows)
		if err != nil {
			return nil, fmt.Errorf("scan notification state: %w", err)
		}
		out = append(out, *st)
	}
	return out, rows.Err()
}

// PurgeOutbox deletes finished entries and closed states older than before.
func (s *PoolStore) PurgeOutbox(ctx context.Context, before time.Time) error {
	if s.pool == nil {
		return fmt.Errorf("purge notifications: notification pool is nil")
	}
	qctx, cancel := s.withTimeout(ctx)
	defer cancel()
	if _, err := s.pool.Exec(qctx, `/* pg_sage */ DELETE FROM sage.notification_outbox
		WHERE status IN ('sent', 'failed', 'cancelled') AND next_attempt_at < $1`,
		before); err != nil {
		return fmt.Errorf("purge notification outbox: %w", err)
	}
	if _, err := s.pool.Exec(qctx, `/* pg_sage */ DELETE FROM sage.notification_state
		WHERE NOT open AND COALESCE(last_sent_at,resolved_at) < $1
		  AND (resolved_at IS NULL OR resolved_at < $1)`, before); err != nil {
		return fmt.Errorf("purge notification state: %w", err)
	}
	return nil
}

var _ Store = (*PoolStore)(nil)
