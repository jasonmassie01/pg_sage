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
	ctx  context.Context
	pool *pgxpool.Pool
}

// BindSubscriptionFindings associates a fleet name with the monitored read
// pool. A departing runtime cannot unregister a replacement under that name.
func (d *Dispatcher) BindSubscriptionFindings(ctx context.Context, db string, pool *pgxpool.Pool) {
	if d == nil || d.outbox == nil || ctx == nil || ctx.Err() != nil || db == "" || pool == nil {
		return
	}
	src := &subscriptionSource{ctx: ctx, pool: pool}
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
SELECT s.subname, f.title, COALESCE(f.rule_id,''),
       (COALESCE(f.detail->'evidence_pending','false'::jsonb) = 'false'::jsonb
         AND f.detail->>'subscription' = s.subname::text
         AND f.detail->'subscription_oid' = to_jsonb(s.oid::bigint)
         AND COALESCE(f.detail->'enabled', to_jsonb(s.subenabled)) = to_jsonb(s.subenabled)) IS TRUE
  FROM sage.findings f
  JOIN pg_catalog.pg_subscription s ON s.oid=$3
   AND s.subdbid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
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
	Name, Title, Rule string
	Verified          bool
}

// ReadSubscription checks the exact database-local OID, independent of the
// control store. Missing and suppressed rows return pgx.ErrNoRows.
func ReadSubscription(ctx context.Context, pool *pgxpool.Pool, category, object, severity string,
) (SubscriptionReading, error) {
	oid := subscriptionOID(object)
	if pool == nil || oid == 0 || !SubscriptionCategory(category) {
		return SubscriptionReading{}, pgx.ErrNoRows
	}
	qctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var r SubscriptionReading
	err := pool.QueryRow(qctx, subscriptionAlertSQL, category, object, oid, severity).
		Scan(&r.Name, &r.Title, &r.Rule, &r.Verified)
	return r, err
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
		return Event{}, "cancelled"
	}
	hold := "pending"
	if e.Data["reminder"] == true {
		hold = "cancelled"
	}
	v, _ := d.subscriptionSources.Load(row.Database)
	src, ok := v.(*subscriptionSource)
	if !ok || src.ctx.Err() != nil {
		return Event{}, hold
	}
	r, err := ReadSubscription(ctx, src.pool, category, object, e.Severity)
	current, _ := d.subscriptionSources.Load(row.Database)
	if ctx.Err() != nil || current != src || src.ctx.Err() != nil {
		return Event{}, hold
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Event{}, "cancelled"
	}
	if err != nil && row.Attempts == 0 && hold == "pending" && e.Severity == "critical" {
		return previousSubscriptionAlert(e, category, object), ""
	}
	if err != nil || !r.Verified {
		return Event{}, hold
	}
	return r.alert(e, category, object), ""
}

func previousSubscriptionAlert(e Event, category, object string) Event {
	const title = "A subscription error was observed"
	const detail = "Current status is unverified. Check the database connection and subscriber log."
	evt := FindingOpenedEvent(title, detail, eventDatabase(e), category, object, e.Severity)
	evt.Type, evt.DedupKey = e.Type, e.DedupKey
	evt.Data["evidence_pending"] = true
	return evt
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
