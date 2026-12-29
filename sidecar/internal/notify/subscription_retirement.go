package notify

import (
	"context"
	"time"
)

func subscriptionClosure(e Event) bool {
	category, _ := e.Data["category"].(string)
	return e.Resolve && SubscriptionCategory(category) &&
		(e.Type == "finding_resolved" || e.Type == "finding_critical")
}

// A retired upgrade path must stop reminders even if its channel is paused.
// The subscription evidence checks still apply only to replication findings.
func closeWhileInactive(e Event) bool {
	return subscriptionClosure(e) || (e.Type == "finding_resolved" &&
		e.Data["category"] == "upgrade_readiness" && e.identityRetired())
}

// A cancelled trigger did not tell anyone about the opening. Do not use
// its scheduled delivery time for the next episode's cooldown.
func cancelSubscriptionOpening(cur *NotifyState, now time.Time) *NotifyState {
	next := *cur
	next.Open, next.ResolvedAt = false, now
	next.FirstSentAt, next.LastSentAt = time.Time{}, time.Time{}
	return &next
}

// A disabled channel still owns its state. Retire it locally, with no send
// and no new recipient. An old closure cannot retire a replacement episode.
func (d *Dispatcher) closeInactiveFinding(ctx context.Context, channel int, e Event) error {
	key := StateKey{Database: eventDatabase(e), DedupKey: EventDedupKey(e), ChannelID: channel}
	_, err := d.outbox.Schedule(ctx, key, func(cur *NotifyState) ScheduleStep {
		if cur == nil || !cur.Open {
			return ScheduleStep{}
		}
		opening, err := decodeEvent(cur.Payload)
		if err != nil || opening.DedupKey != key.DedupKey {
			return ScheduleStep{}
		}
		for _, field := range []string{"finding_id", "finding_created_at"} {
			if raw, present := opening.Data[field]; present {
				stamp, ok := raw.(string)
				if !ok || stamp == "" || e.Data[field] != stamp {
					return ScheduleStep{}
				}
			}
		}
		now := d.clock()
		next := *cur
		next.Open, next.ResolvedAt = false, now
		step := ScheduleStep{State: &next, CancelPending: true}
		if cur.FirstSentAt.After(now) {
			step.State = cancelSubscriptionOpening(cur, now)
		}
		return step
	})
	return err
}
