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

func (d *Dispatcher) currentOpeningSource(ctx context.Context, db string,
	src *subscriptionSource) bool {
	current, _ := d.subscriptionSources.Load(db)
	return src != nil && current == src && src.ctx.Err() == nil && ctx.Err() == nil
}

// The source read finishes outside the route lock. Re-enter the control
// store only to return a held or cancelled claim. A successful read must
// still belong to the current binding and the original delivery window.
func (d *Dispatcher) finishOpeningRead(ctx context.Context, row OutboxEntry, e Event,
	src *subscriptionSource, status string, expires time.Time,
) string {
	now := d.clock()
	if row.leaseExpired(now) {
		return "cancelled" // The next lease owns this entry.
	}
	if src != nil && !d.currentOpeningSource(ctx, row.Database, src) {
		status = "pending"
	}
	if status == "" && (expires.IsZero() || now.Before(expires)) {
		return ""
	}
	_, outcome := d.guardOpening(ctx, row, e, src, status)
	return outcome
}

// Check the route and claim before the final source read. Only a first
// subscription opening has a 24-hour lifetime, including on older routes
// where the start time is known only under this lock.
func (d *Dispatcher) guardOpening(ctx context.Context, row OutboxEntry, e Event,
	src *subscriptionSource, status string,
) (expires time.Time, outcome string) {
	key := StateKey{Database: row.Database, DedupKey: row.DedupKey, ChannelID: row.ChannelID}
	_, err := d.outbox.Schedule(ctx, key, func(cur *NotifyState) ScheduleStep {
		now := d.clock()
		if row.leaseExpired(now) {
			status = "cancelled" // Another worker can now claim the lease.
			return ScheduleStep{}
		}
		start, active := openingStart(cur, row, e)
		if active && upgradeOpening(e) {
			return d.guardUpgradeClaim(ctx, row, src, &status, now)
		}
		if !d.currentOpeningSource(ctx, row.Database, src) {
			status = "pending"
		}
		if e.Data["reminder"] != true {
			expires = start.Add(24 * time.Hour)
		}
		row.LastError = ""
		switch {
		case !active, status == "cancelled":
			status = "cancelled"
		case !expires.IsZero() && !now.Before(expires):
			status = "cancelled"
			row.LastError = "Opening expired. Check the latest subscription reading."
		case status == "":
			return confirmClaim(row, &status)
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
		return expires, "failed"
	}
	return expires, status
}

// A batch or a channel lookup may outlive the lease. An owed recovery
// belongs to its original row even when the route has closed or reopened.
// Subscription and upgrade openings verify their claim at the route guard.
func (d *Dispatcher) checkDeliveryLookup(ctx context.Context, row OutboxEntry,
	e Event, cause error) string {
	at := d.clock()
	if row.leaseExpired(at) {
		return "cancelled"
	}
	recovery := row.Event == "finding_resolved" || subscriptionClosure(e)
	if !recovery && (cause == nil || !queuedSubscription(row)) {
		return ""
	}
	key := StateKey{Database: row.Database, DedupKey: row.DedupKey, ChannelID: row.ChannelID}
	row.Status = ""
	_, err := d.outbox.Schedule(ctx, key, func(cur *NotifyState) ScheduleStep {
		if row.leaseExpired(d.clock()) {
			row.Status = "cancelled"
			return ScheduleStep{}
		}
		if cause == nil {
			return confirmClaim(row, &row.Status)
		}
		o := attemptOutcome(row, at, cause)
		row.Status, row.Attempts = o.Status, o.Attempts
		row.NextAttemptAt, row.LastError = o.NextAttemptAt, o.LastError
		if !recovery && row.Status == "pending" {
			if _, active := openingStart(cur, row, e); !active {
				row.Status = "cancelled"
			}
		}
		return ScheduleStep{returnClaim: &row}
	})
	if err != nil {
		d.logFn("ERROR", "record receiver lookup for alert %d: %v", row.ID, err)
		return "failed"
	}
	if row.Status == "" && row.leaseExpired(d.clock()) {
		return "cancelled"
	}
	if row.Status == "failed" {
		d.logFn("ERROR", "alert %d stopped after %d attempts: %s",
			row.ID, row.Attempts, row.LastError)
	}
	return row.Status
}
