package notify

import (
	"context"
	"maps"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SubscriptionOwner returns the lifetime of the published reader for this
// exact pool. An alias may already have a replacement on another database.
func (d *Dispatcher) SubscriptionOwner(db string, pool *pgxpool.Pool) (context.Context, bool) {
	v, _ := d.subscriptionSources.Load(db)
	src, _ := v.(*subscriptionSource)
	if src == nil || src.pool != pool || src.ctx.Err() != nil {
		return nil, false
	}
	return src.ctx, true
}

const subscriptionQueuedAt = "subscription_queued_at"

// The state and its trigger keep the same stamp through retries, reminders
// and restarts. A later opening on the same key gets a different stamp.
func openingStamp(e Event) string {
	if upgradeOpening(e) {
		return "upgrade_queued_at"
	}
	return subscriptionQueuedAt
}

func upgradeOpening(e Event) bool {
	return !e.Resolve && e.Type == "finding_opened" && e.Data["category"] == "upgrade_readiness"
}

func subscriptionPage(e Event) bool {
	category, _ := e.Data["category"].(string)
	return !e.Resolve && e.Type == "finding_opened" && e.Severity == "critical" &&
		SubscriptionCategory(category)
}

func stampOpening(e Event, now time.Time) Event {
	category, _ := e.Data["category"].(string)
	if upgradeOpening(e) || (!e.Resolve && SubscriptionCategory(category) &&
		(e.Type == "finding_opened" || e.Type == "finding_critical")) {
		e.Data = maps.Clone(e.Data)
		e.Data[openingStamp(e)] = now.UTC().Format(time.RFC3339Nano)
	}
	return e
}

// A pre-upgrade opening has only the route's first delivery time. Do not
// let it match a newer stamped episode or an opening scheduled after it.
func openingStart(cur *NotifyState, row OutboxEntry, e Event) (time.Time, bool) {
	if cur == nil || !cur.Open || cur.Severity != e.Severity ||
		cur.FirstSentAt.IsZero() || row.NextAttemptAt.Before(cur.FirstSentAt) {
		return time.Time{}, false
	}
	active, err := decodeEvent(cur.Payload)
	field := openingStamp(e)
	stamp, stamped := e.Data[field]
	raw, valid := stamp.(string)
	if err != nil || active.Resolve || active.DedupKey != row.DedupKey ||
		stamped && !valid || active.Data[field] != stamp {
		return time.Time{}, false
	}
	// Two claims can share a clock tick across an alias change.
	if !sameSubscriptionEpisode(active, e) {
		return time.Time{}, false
	}
	if !stamped {
		return cur.FirstSentAt, true
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	// The queue stamp owns the 24-hour lifetime. FirstSentAt is the
	// policy's scheduled release, which can move on a return.
	return at, err == nil
}

// The subscription read precedes this lock. Upgrade delivery checks its
// finding after releasing the lock and returns here only to give back a
// claim. No database connection spans another store's read or a send.
func (d *Dispatcher) guardOpening(ctx context.Context, row OutboxEntry, e Event,
	src *subscriptionSource, status string,
) string {
	key := StateKey{Database: row.Database, DedupKey: row.DedupKey, ChannelID: row.ChannelID}
	_, err := d.outbox.Schedule(ctx, key, func(cur *NotifyState) ScheduleStep {
		now := d.clock()
		if !row.claimedUntil.IsZero() && !now.Before(row.claimedUntil) {
			status = "cancelled" // Another worker can now claim the lease.
			return ScheduleStep{}
		}
		start, active := openingStart(cur, row, e)
		// An upgrade warning has no subscription sample or per-sample expiry.
		if active && upgradeOpening(e) {
			return d.guardUpgradeClaim(ctx, row, src, &status, now)
		}
		current, _ := d.subscriptionSources.Load(row.Database)
		if src == nil || current != src || src.ctx.Err() != nil || ctx.Err() != nil {
			status = "pending"
		}
		row.LastError = ""
		switch {
		case !active, status == "cancelled":
			status = "cancelled"
		case e.Data["reminder"] != true && !now.Before(start.Add(24*time.Hour)):
			status = "cancelled"
			row.LastError = "Opening expired. Check the latest subscription reading."
		case status == "" && queuedSubscription(row):
			return confirmSubscription(row, &status)
		case status == "":
			return ScheduleStep{}
		case e.Data["reminder"] == true:
			status = "cancelled"
		default:
			row.LastError = "Check database registration, subscription evidence and prior silences."
		}
		row.Status, row.NextAttemptAt = status, now
		if status == "pending" {
			row.NextAttemptAt = now.Add(30 * time.Second)
		}
		step := ScheduleStep{returnClaim: &row}
		if active && status == "cancelled" && e.Data["reminder"] != true {
			step.State = cancelSubscriptionOpening(cur, now)
		}
		return step
	})
	if err != nil {
		d.logFn("ERROR", "verify alert %d against its open route: %v", row.ID, err)
		return "failed"
	}
	return status
}

// Only a live lease may return a lookup error or send a stamped closure.
// A closure can still be owed on a closed or replaced route. Successful
// openings have a later guard after reading the current subscriber.
func (d *Dispatcher) checkSubscriptionLookup(ctx context.Context, row OutboxEntry,
	e Event, cause error) string {
	if subscriptionClosure(e) {
		if _, stamped := subscriptionStamp(e); !stamped {
			return ""
		}
	} else if cause == nil || !queuedSubscription(row) {
		return ""
	}
	key := StateKey{Database: row.Database, DedupKey: row.DedupKey, ChannelID: row.ChannelID}
	at := d.clock()
	row.Status = ""
	_, err := d.outbox.Schedule(ctx, key, func(cur *NotifyState) ScheduleStep {
		if !row.claimedUntil.IsZero() && !d.clock().Before(row.claimedUntil) {
			row.Status = "cancelled"
			return ScheduleStep{}
		}
		if cause == nil {
			return confirmSubscription(row, &row.Status)
		}
		o := attemptOutcome(row, at, cause)
		row.Status, row.Attempts = o.Status, o.Attempts
		row.NextAttemptAt, row.LastError = o.NextAttemptAt, o.LastError
		if !e.Resolve && row.Status == "pending" {
			if _, active := openingStart(cur, row, e); !active {
				row.Status = "cancelled"
			}
		}
		return ScheduleStep{returnClaim: &row}
	})
	if err != nil {
		d.logFn("ERROR", "record subscription lookup for alert %d: %v", row.ID, err)
		return "failed"
	}
	if row.Status == "failed" {
		d.logFn("ERROR", "subscription alert %d stopped after %d attempts: %s",
			row.ID, row.Attempts, row.LastError)
	}
	return row.Status
}
