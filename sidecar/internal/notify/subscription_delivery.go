package notify

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/card"
)

type subscriptionSource struct {
	ctx     context.Context
	pool    *pgxpool.Pool
	cadence func() time.Duration
}

// BindSubscriptionFindings associates a fleet name with the monitored read
// pool. A departing runtime cannot unregister a replacement under that name.
func (d *Dispatcher) BindSubscriptionFindings(ctx context.Context, db string, pool *pgxpool.Pool) {
	d.BindSubscriptionSource(ctx, db, pool, 0)
}

// BindSubscriptionSource uses the slower of collection and analysis for
// freshness. Without a configured interval the default upper bound applies.
func (d *Dispatcher) BindSubscriptionSource(
	ctx context.Context, db string, pool *pgxpool.Pool, cadence time.Duration,
) {
	d.bindSubscription(ctx, db, pool, func() time.Duration { return cadence })
}

// BindSubscriptionMonitor samples this database's cadence on each delivery
// check. A schedule change leaves the source identity and its leases intact.
func (d *Dispatcher) BindSubscriptionMonitor(
	ctx context.Context, db string, pool *pgxpool.Pool, cadence func() time.Duration,
) {
	if cadence == nil {
		d.BindSubscriptionFindings(ctx, db, pool)
		return
	}
	d.bindSubscription(ctx, db, pool, cadence)
}

func (d *Dispatcher) bindSubscription(
	ctx context.Context, db string, pool *pgxpool.Pool, cadence func() time.Duration,
) {
	if d == nil || d.outbox == nil || ctx == nil || ctx.Err() != nil || db == "" || pool == nil {
		return
	}
	src := &subscriptionSource{ctx: ctx, pool: pool, cadence: cadence}
	d.subscriptionSources.Store(db, src)
	context.AfterFunc(ctx, func() { d.subscriptionSources.CompareAndDelete(db, src) })
}

// SubscriptionCategory restricts rechecks to logical replication findings.
func SubscriptionCategory(category string) bool {
	return category == "subscription_errors" || category == "subscription_lag"
}

// Only project the current display fields. Neither catalog connection data
// nor the finding's historical SQL or recommendation belong in a page.
const subscriptionAlertSQL = `/* pg_sage */
SELECT s.subname, f.title, COALESCE(f.rule_id,''), f.id, f.created_at, f.last_seen,
       clock_timestamp(), CASE WHEN f.detail ? 'read_at'
            THEN COALESCE(f.detail->>'read_at','') END,
       to_regclass('pg_catalog.pg_stat_subscription_stats') IS NOT NULL,
       CASE WHEN f.detail ? 'stats_reset' THEN COALESCE(f.detail->>'stats_reset','') END,
       (COALESCE(f.detail->'evidence_pending','false'::jsonb) = 'false'::jsonb
         AND COALESCE(f.detail->'legacy_suppression_review','false'::jsonb) = 'false'::jsonb
         AND NOT EXISTS (SELECT 1 FROM sage.findings h
             WHERE h.category=$1 AND h.object_identifier='subscription:'||s.subname::text
               AND h.status='suppressed'
               AND (h.suppressed_until IS NULL OR h.suppressed_until > now()))
         AND f.detail->>'subscription' = s.subname::text
         AND f.detail->'subscription_oid' = to_jsonb(s.oid::bigint)
         AND COALESCE(f.detail->'enabled', to_jsonb(s.subenabled)) = to_jsonb(s.subenabled)
         AND CASE
           WHEN f.category <> 'subscription_lag' THEN true
           WHEN NOT s.subenabled THEN false
           WHEN f.detail->'worker_running' = 'false'::jsonb THEN w.pid IS NULL
           WHEN f.detail->'worker_running' = 'true'::jsonb THEN w.pid IS NOT NULL
             AND f.detail->>'lag_source' = w.source
             AND f.detail->>w.source =
                 to_char(w.stamp AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"')
           ELSE false END) IS TRUE
  FROM sage.findings f
  JOIN pg_catalog.pg_subscription s ON s.oid=$3
   AND s.subdbid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
  LEFT JOIN LATERAL (
      SELECT st.pid, COALESCE(st.last_msg_receipt_time,st.latest_end_time) AS stamp,
             CASE WHEN st.last_msg_receipt_time IS NULL THEN 'latest_end_time'
                  ELSE 'last_msg_receipt_time' END AS source
        FROM pg_catalog.pg_stat_subscription st
       WHERE f.category='subscription_lag' AND st.subid=s.oid
         AND COALESCE(to_jsonb(st)->>'worker_type','apply')='apply'
         AND to_jsonb(st)->>'relid' IS NULL AND to_jsonb(st)->>'leader_pid' IS NULL
       ORDER BY st.pid NULLS LAST LIMIT 1) w ON true
 WHERE f.category=$1 AND f.object_identifier=$2 AND f.status='open'
   AND f.object_type='subscription' AND f.severity=$4
   AND NOT EXISTS (SELECT 1 FROM sage.findings h
       WHERE h.category=$1 AND h.object_identifier=$2 AND h.status='suppressed'
         AND (h.suppressed_until IS NULL OR h.suppressed_until > now()))`

func subscriptionOID(object string) uint32 {
	s, ok := strings.CutPrefix(object, "subscription-oid:")
	oid, err := strconv.ParseUint(s, 10, 32)
	if !ok || err != nil || strconv.FormatUint(oid, 10) != s {
		return 0
	}
	return uint32(oid)
}

// SubscriptionReading identifies an open finding on the original subscriber.
// A false Verified means the catalog and the latest finding do not yet agree.
type SubscriptionReading struct {
	Name, Title, Rule   string
	ID                  int64
	CreatedAt, LastSeen time.Time
	Verified            bool
}

// ReadSubscription checks the exact database-local OID, independent of the
// control store. Missing or suppressed episodes return pgx.ErrNoRows.
// A reset holds the opening until the analyzer refreshes or closes it.
func ReadSubscription(ctx context.Context, pool *pgxpool.Pool, category, object, severity string,
	cadence time.Duration,
) (SubscriptionReading, error) {
	return ReadCurrentSubscription(ctx, pool, category, object, severity,
		func() time.Duration { return cadence })
}

// ReadCurrentSubscription samples the active window after both subscriber
// queries. A settings change can take effect while either query is running.
func ReadCurrentSubscription(ctx context.Context, pool *pgxpool.Pool,
	category, object, severity string, cadence func() time.Duration,
) (SubscriptionReading, error) {
	oid := subscriptionOID(object)
	if pool == nil || oid == 0 || !SubscriptionCategory(category) {
		return SubscriptionReading{}, pgx.ErrNoRows
	}
	qctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var r SubscriptionReading
	var now time.Time
	var stamp, reset *string
	var hasStats bool
	err := pool.QueryRow(qctx, subscriptionAlertSQL, category, object, oid, severity).
		Scan(&r.Name, &r.Title, &r.Rule, &r.ID, &r.CreatedAt, &r.LastSeen,
			&now, &stamp, &hasStats, &reset, &r.Verified)
	r.Verified = err == nil && r.Verified
	if r.Verified && category == "subscription_errors" && hasStats {
		r.Verified, err = sameSubscriptionEpoch(qctx, pool, oid, r.LastSeen, stamp, reset)
	}
	var interval time.Duration
	if cadence != nil {
		interval = cadence()
	}
	r.Verified = r.Verified && recentSubscription(now, r.LastSeen, stamp, interval)
	return r, err
}

// A reset between collection and delivery invalidates all previous deltas.
// Keep the same pending delivery. Cancelling it here could race the first
// reading after the reset. PG14 has no such view and never parses this query.
func sameSubscriptionEpoch(ctx context.Context, pool *pgxpool.Pool, oid uint32,
	seen time.Time, stamp, reset *string,
) (bool, error) {
	const query = `/* pg_sage */ SELECT stats_reset
        FROM pg_catalog.pg_stat_subscription_stats WHERE subid=$1`
	var current *time.Time
	err := pool.QueryRow(ctx, query, oid).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || current == nil {
		return err == nil && reset == nil, err
	}
	if stamp != nil {
		seen, err = time.Parse(time.RFC3339Nano, *stamp)
		if err != nil {
			return false, nil
		}
	}
	if current.After(seen) {
		return false, nil
	}
	if reset == nil {
		return stamp == nil, nil // Legacy reading with only last_seen.
	}
	at, err := time.Parse(time.RFC3339Nano, *reset)
	return err == nil && current.Equal(at), nil
}

// Both clocks come from the subscriber, never the control store or the host.
// Older observations use last_seen alone. An explicit bad read_at is a gap.
func recentSubscription(now, seen time.Time, stamp *string, cadence time.Duration) bool {
	if cadence <= 0 || cadence > 10*time.Minute {
		cadence = 10 * time.Minute
	}
	cutoff := now.Add(-2 * cadence)
	if !seen.After(cutoff) || seen.After(now) {
		return false
	}
	if stamp == nil {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, *stamp)
	return err == nil && at.After(cutoff) && !at.After(now)
}

// Keep the original deduplication key. Replay can also supply the precise
// source episode. Do not round an int64 finding ID through a JSON number.
func (r SubscriptionReading) matches(e Event) bool {
	if id, ok := e.Data["finding_id"]; ok && id != strconv.FormatInt(r.ID, 10) {
		return false
	}
	if created, ok := e.Data["finding_created_at"]; ok {
		raw, _ := created.(string)
		at, err := time.Parse(time.RFC3339Nano, raw)
		return err == nil && at.Equal(r.CreatedAt)
	}
	return true
}

// Recheck after claiming, including on retries and quiet-hour releases. An
// observation gap never becomes a recovery, nor does it consume a send attempt.
func (d *Dispatcher) subscriptionDelivery(ctx context.Context, row OutboxEntry, e Event,
) (Event, string) {
	category, _ := e.Data["category"].(string)
	if e.Resolve || !SubscriptionCategory(category) ||
		(e.Type != "finding_opened" && e.Type != "finding_critical") {
		return e, ""
	}
	object, _ := e.Data["object"].(string)
	key := findingAlertKey(row.Database, category, object)
	if e.Type == "finding_critical" {
		key = FindingCriticalEvent("", "", row.Database, category, object).DedupKey
	}
	if subscriptionOID(object) == 0 || row.Database == "" || row.Database != eventDatabase(e) ||
		row.Event != e.Type || row.DedupKey != key || e.DedupKey != key {
		return Event{}, d.holdDelivery(ctx, row, "cancelled", "")
	}
	v, _ := d.subscriptionSources.Load(row.Database)
	src, _ := v.(*subscriptionSource)
	// Hold an observed gap even if fresh evidence arrives during the lock
	// wait. A healthy first sample cannot authorize a later transport.
	_, status := src.subscriptionStatus(ctx, e, category, object)
	expires, outcome := d.guardOpening(ctx, row, e, src, status)
	if outcome != "" {
		return Event{}, outcome
	}
	r, status := src.subscriptionStatus(ctx, e, category, object)
	if outcome := d.finishOpeningRead(ctx, row, e, src, status, expires); outcome != "" {
		return Event{}, outcome
	}
	return r.alert(e, category, object), ""
}

func (src *subscriptionSource) subscriptionStatus(ctx context.Context, e Event,
	category, object string,
) (SubscriptionReading, string) {
	if src == nil || src.ctx.Err() != nil {
		return SubscriptionReading{}, "pending"
	}
	r, err := ReadCurrentSubscription(ctx, src.pool, category, object, e.Severity, src.cadence)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !r.matches(e):
		return r, "cancelled"
	case err != nil || !r.Verified:
		return r, "pending"
	default:
		return r, ""
	}
}

func (r SubscriptionReading) alert(e Event, category, object string) Event {
	db := eventDatabase(e)
	view := card.FromFact(card.Fact{
		ID:           card.FindingID(db, category, "subscription", object, r.Rule),
		DatabaseName: db, Category: category, Object: r.Name, Title: r.Title, Severity: e.Severity,
	})
	evt := FindingOpenedEvent(view.Title, view.Effect, db, category, object, e.Severity)
	evt.Type, evt.DedupKey, evt.Card = e.Type, e.DedupKey, &view
	if e.Data["reminder"] == true {
		seconds, _ := e.Data["open_for_seconds"].(float64)
		return asReminder(evt, time.Duration(seconds)*time.Second)
	}
	return evt
}
