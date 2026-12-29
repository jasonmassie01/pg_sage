package notify

import (
	"context"
	"maps"
	"time"
)

// The state and its trigger keep the same stamp through retries, reminders
// and restarts. A later opening on the same key gets a different stamp.
const subscriptionQueuedAt = "subscription_queued_at"

func subscriptionPage(e Event) bool {
	category, _ := e.Data["category"].(string)
	return !e.Resolve && e.Type == "finding_opened" && e.Severity == "critical" &&
		SubscriptionCategory(category)
}

func subscriptionQueueEvent(e Event, now time.Time) Event {
	category, _ := e.Data["category"].(string)
	if !e.Resolve && SubscriptionCategory(category) &&
		(e.Type == "finding_opened" || e.Type == "finding_critical") {
		e.Data = maps.Clone(e.Data)
		e.Data[subscriptionQueuedAt] = now.UTC().Format(time.RFC3339Nano)
	}
	return e
}

// A pre-upgrade opening has only the route's first delivery time. Do not
// let it match a newer stamped episode or an opening scheduled after it.
func subscriptionStart(cur *NotifyState, row OutboxEntry, e Event) (time.Time, bool) {
	if cur == nil || !cur.Open || cur.Severity != e.Severity ||
		cur.FirstSentAt.IsZero() || row.NextAttemptAt.Before(cur.FirstSentAt) {
		return time.Time{}, false
	}
	active, err := decodeEvent(cur.Payload)
	stamp, stamped := e.Data[subscriptionQueuedAt]
	raw, valid := stamp.(string)
	if err != nil || active.Resolve || active.DedupKey != row.DedupKey ||
		stamped && !valid || active.Data[subscriptionQueuedAt] != stamp {
		return time.Time{}, false
	}
	if !stamped {
		return cur.FirstSentAt, true
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	return maxTime(cur.FirstSentAt, at), err == nil
}

// Do the monitored read before taking this lock. A close either cancels a
// pending entry or closes the state first. A held claim can never slip back
// into the queue in between. No database connection spans a transport send.
func (d *Dispatcher) guardSubscription(ctx context.Context, row OutboxEntry, e Event,
	src *subscriptionSource, status string,
) string {
	key := StateKey{Database: row.Database, DedupKey: row.DedupKey, ChannelID: row.ChannelID}
	_, err := d.outbox.Schedule(ctx, key, func(cur *NotifyState) ScheduleStep {
		now := d.clock()
		if !row.claimedUntil.IsZero() && !now.Before(row.claimedUntil) {
			status = "cancelled" // Another worker can now claim the lease.
			return ScheduleStep{}
		}
		start, active := subscriptionStart(cur, row, e)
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
		step := ScheduleStep{subscriptionHold: &row}
		if active && status == "cancelled" && e.Data["reminder"] != true {
			step.State = cancelSubscriptionOpening(cur, now)
		}
		return step
	})
	if err != nil {
		d.logFn("ERROR", "verify subscription alert %d against its open route: %v", row.ID, err)
		return "failed"
	}
	return status
}
