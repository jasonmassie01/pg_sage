package notify

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// Keep the channel/key pairing after rules change. No reader may introduce
// a new recipient on a close, even when the severity changed in between.
type recoveryRoutes interface {
	recoveryChannels(context.Context, Event) ([]int, bool, error)
}

// The current route can describe a different finding on the same alias.
// Only a fully identified recovery can look beyond it. A sent receipt for
// that exact finding and channel is still required under the route lock.
func stampedRecovery(e Event) bool {
	category, _ := e.Data["category"].(string)
	object, _ := e.Data["object"].(string)
	_, stamped := subscriptionStamp(e)
	return stamped && e.Resolve && e.Type == "finding_resolved" && object != "" &&
		(SubscriptionCategory(category) || category == "upgrade_readiness") &&
		e.DedupKey == findingAlertKey(eventDatabase(e), category, object)
}

func (s *PoolStore) recoveryChannels(ctx context.Context, e Event) ([]int, bool, error) {
	if s.pool == nil {
		return nil, false, errors.New("notification pool is unavailable")
	}
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	var ids []int
	var known bool
	err := s.pool.QueryRow(ctx, `/* pg_sage */
 SELECT array_agg(channel_id ORDER BY channel_id) FILTER (WHERE open OR $3), count(*) > 0
 FROM sage.notification_state WHERE database=$1 AND dedup_key=$2`,
		eventDatabase(e), EventDedupKey(e), stampedRecovery(e)).Scan(&ids, &known)
	return ids, known, err
}

func (m *MemoryStore) recoveryChannels(_ context.Context, e Event) ([]int, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db, key, stamped := eventDatabase(e), EventDedupKey(e), stampedRecovery(e)
	var channels []int
	var known bool
	for k, st := range m.states {
		if k.Database != db || k.DedupKey != key {
			continue
		}
		known = true
		if st.Open || stamped {
			channels = append(channels, k.ChannelID)
		}
	}
	sort.Ints(channels)
	return channels, known, nil
}

func tracked(e Event) bool {
	return Throttled(e.Type) || e.incident() && e.DedupKey != "" && eventDatabase(e) != ""
}

func (d *Dispatcher) transitionRoutes(ctx context.Context, e Event) ([]Rule, error) {
	if routes, ok := d.outbox.(recoveryRoutes); ok && e.Resolve && tracked(e) {
		ids, known, err := routes.recoveryChannels(ctx, e)
		if err != nil {
			return nil, err
		}
		// Pre-state finding alerts used the legacy event's explicit routes.
		// Never use a new class subscription or fall back after a known close.
		if !known && (e.Type == "finding_critical" || e.Type == "finding_resolved") {
			rs, err := d.loadMatchingRules(ctx, e.Type)
			if err != nil {
				return nil, err
			}
			// Policy suppresses modern resolves with no opening on that channel.
			return distinctRoutes(rs, e.Severity), nil
		}
		rules := make([]Rule, 0, len(ids))
		for _, id := range ids {
			rules = append(rules, Rule{ChannelID: id, Enabled: true, MinSeverity: "info", Event: e.Type})
		}
		return rules, nil
	}
	rs, err := d.matchingRules(ctx, e)
	partial := d.outbox != nil && subscriptionPage(e)
	if err != nil && !partial {
		return nil, err
	}
	if e.Type == "finding_opened" && e.Severity == "critical" {
		old, readErr := d.loadMatchingRules(ctx, "finding_critical")
		if readErr != nil && !partial {
			return nil, readErr
		}
		if readErr != nil {
			err = errors.Join(err, readErr)
		} else {
			rs = append(rs, old...)
		}
	}
	return distinctRoutes(rs, e.Severity), err
}

func distinctRoutes(rs []Rule, severity string) []Rule {
	byChannel := make(map[int]int)
	result := make([]Rule, 0, len(rs))
	for _, r := range rs {
		if i, found := byChannel[r.ChannelID]; found {
			if !SeverityMeetsMin(severity, result[i].MinSeverity) &&
				SeverityMeetsMin(severity, r.MinSeverity) {
				result[i] = r
			}
			continue
		}
		// Keep one rule for ruleTarget's debug line even when none qualifies.
		byChannel[r.ChannelID] = len(result)
		result = append(result, r)
	}
	return result
}

func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// The opening delivery was still waiting when the condition cleared.
// Tell both facts, and cancel the old delivery in the same transaction.
func combinedClose(step *ScheduleStep) error {
	if step.State != nil && step.State.Reminders > 0 {
		return nil // Cancelling a reminder does not make the original alert unseen.
	}
	evt, err := decodeEvent(step.Entry.Payload)
	if err != nil {
		return err
	}
	if evt.identityRetired() {
		return nil
	}
	evt.Body = "The issue ended before the earlier message could be delivered.\n" + evt.Body
	payload, err := encodeEvent(evt)
	if err != nil {
		return err
	}
	step.Entry.Payload = payload
	return nil
}

func combineClose(ctx context.Context, tx pgx.Tx, key StateKey, step *ScheduleStep) error {
	// The worker takes only the oldest entry on this key. A page must not
	// wait for quiet hours, overtake a close, or shorten a transport retry.
	if step.subscriptionPage {
		_, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.notification_outbox
		    SET next_attempt_at=$4
		    WHERE database=$1 AND dedup_key=$2 AND channel_id=$3 AND status='pending'
		      AND event='finding_resolved' AND attempts=0 AND next_attempt_at>$4`,
			key.Database, key.DedupKey, key.ChannelID, step.Entry.NextAttemptAt)
		if err != nil {
			return fmt.Errorf("schedule recovery before page: %w", err)
		}
		return nil
	}
	// History may accept a recovery for an earlier delivery. That skips
	// combination, but the unsent promotion still loses its cooldown.
	if !step.Closing || step.Entry == nil {
		if step.CancelPending && step.restoreCooldown {
			return restoreReceipt(ctx, tx, key, step)
		}
		return nil
	}
	result, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.notification_outbox
 SET status='cancelled' WHERE database=$1 AND dedup_key=$2 AND channel_id=$3
 AND status='pending' AND event IN ('finding_opened','finding_critical',
 'incident_detected','incident_escalated')`, key.Database, key.DedupKey, key.ChannelID)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return nil
	}
	if step.restoreCooldown {
		if err := restoreReceipt(ctx, tx, key, step); err != nil {
			return err
		}
	}
	return combinedClose(step)
}

// A worker can miss the scheduled release. Only a real delivery warrants
// a cooldown once the route lock cancels the waiting warning or reminder.
func restoreReceipt(ctx context.Context, tx pgx.Tx, key StateKey, step *ScheduleStep) error {
	const q = `/* pg_sage */ SELECT max(next_attempt_at) FROM sage.notification_outbox
	    WHERE database=$1 AND dedup_key=$2 AND channel_id=$3
	      AND status='sent' AND event='finding_opened'`
	var sent *time.Time
	if err := tx.QueryRow(ctx, q, key.Database, key.DedupKey, key.ChannelID).Scan(&sent); err != nil {
		return fmt.Errorf("read previous delivery before closing a deferred finding: %w", err)
	}
	var last time.Time
	if sent != nil {
		last = *sent
	}
	step.useReceipt(last)
	return nil
}

func (s *ScheduleStep) useReceipt(last time.Time) {
	if s.State.Reminders > 0 {
		// The opening can be older than the receipt retention window.
		last = maxTime(last, s.State.FirstSentAt)
	} else {
		s.State.FirstSentAt = time.Time{}
	}
	s.State.LastSentAt = last
}
