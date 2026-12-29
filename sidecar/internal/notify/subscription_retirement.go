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

// A matching recovery or retirement stops reminders on a paused channel.
// Keep legacy upgrade retirements that predate the finding stamp.
func closeWhileInactive(e Event) bool {
	return subscriptionClosure(e) || stampedRecovery(e) || (e.Type == "finding_resolved" &&
		e.Data["category"] == "upgrade_readiness" && e.identityRetired())
}

// Only the currently open legacy upgrade route can match by ID alone.
// A supplied creation stamp, even if malformed, must never be ignored.
func matchesInactiveStamp(opening, close Event) bool {
	if stamp, valid := subscriptionStamp(opening); valid {
		return stamp.matches(close)
	}
	_, created := opening.Data["finding_created_at"]
	return !created && upgradeOpening(opening) && opening.Data["finding_id"] != nil &&
		matchesOpeningFields(opening, close)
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
	var receipt *OutboxEntry
	if stampedRecovery(e) {
		payload, err := encodeEvent(e)
		if err != nil {
			return err
		}
		// Receipt history admits this once, only for a previously sent
		// opening. A newer episode still owns the current route.
		receipt = &OutboxEntry{Database: key.Database, DedupKey: key.DedupKey,
			ChannelID: channel, Event: e.Type, Payload: payload,
			Status: "cancelled", NextAttemptAt: d.clock()}
	}
	_, err := d.outbox.Schedule(ctx, key, func(cur *NotifyState) ScheduleStep {
		if cur == nil {
			return ScheduleStep{}
		}
		step := ScheduleStep{recovery: receipt}
		if !cur.Open {
			return step
		}
		opening, err := decodeEvent(cur.Payload)
		if err != nil || opening.DedupKey != key.DedupKey {
			return step
		}
		if receipt != nil {
			if !matchesInactiveStamp(opening, e) {
				return step
			}
		} else if !matchesOpeningFields(opening, e) {
			return step
		}
		now := d.clock()
		next := *cur
		next.Open, next.ResolvedAt = false, now
		step.State, step.CancelPending = &next, true
		if cur.FirstSentAt.After(now) {
			step.State = cancelSubscriptionOpening(cur, now)
		}
		return step
	})
	return err
}
