package notify

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// A resumed opening already owns a specific outbox row. Only new
// subscription attempts and a suppressed close need the history lookup.
func (s *ScheduleStep) historyCandidate(cur *NotifyState) *OutboxEntry {
	if s.recovery != nil {
		return s.recovery
	}
	if cur == nil || s.State == nil || s.Entry == nil || s.Entry.ID != 0 ||
		!s.subscriptionRepeat && !queuedSubscription(*s.Entry) {
		return nil
	}
	return s.Entry
}

// The route lock spans the lookup and decision. A reminder needs only
// outstanding rows. A close needs the last matching delivery or resolution.
func (s *ScheduleStep) checkFindingHistory(cur *NotifyState,
	prior func(OutboxEntry, bool) ([]OutboxEntry, error)) error {
	entry := s.historyCandidate(cur)
	if entry == nil {
		return nil
	}
	incoming, err := decodeEvent(entry.Payload)
	if err != nil {
		return err
	}
	id, stamped := subscriptionStamp(incoming)
	if s.recovery == nil && !s.subscriptionRepeat && (!stamped || !interruptibleOpening(incoming)) {
		return nil
	}
	rows, err := prior(*entry, s.subscriptionRepeat)
	if err != nil {
		return err
	}
	for i, row := range rows {
		old, err := decodeEvent(row.Payload)
		if err != nil {
			return err
		}
		other, valid := subscriptionStamp(old)
		if stamped != valid || id.ID != other.ID || !id.CreatedAt.Equal(other.CreatedAt) {
			continue
		}
		if s.subscriptionRepeat {
			if sameRepeatTrigger(incoming, old) {
				s.skipRepeat()
				return nil
			}
			continue
		}
		if old.Resolve {
			return nil // The next opening after a matching close is new.
		}
		if s.recovery != nil {
			if row.Status == "sent" && old.Type == "finding_opened" {
				return s.acceptRecovery(incoming, rows)
			}
			continue
		}
		if old.Severity == incoming.Severity && interruptibleOpening(old) {
			return s.knownOpening(row, old, incoming, rows[:i])
		}
	}
	return nil
}

// Keep the pending trigger cancellation, but never combine an unseen
// escalation with a recovery for an opening the recipient did receive.
// An unrelated replacement keeps its current state, open or closed.
func (s *ScheduleStep) acceptRecovery(e Event, rows []OutboxEntry) error {
	s.Entry, s.Closing = s.recovery, false
	if s.State != nil {
		s.State.ResolvedAt = s.Entry.NextAttemptAt
		return nil
	}
	if !subscriptionClosure(e) || s.Entry.Status != "pending" {
		return nil
	}
	// The page may have arrived first. Release this new close and earlier
	// quiet closes by its deadline, without changing any transport backoff.
	for _, row := range rows {
		if row.Status != "pending" || !row.NextAttemptAt.Before(s.Entry.NextAttemptAt) {
			continue
		}
		page, err := decodeEvent(row.Payload)
		if err != nil {
			return err
		}
		if subscriptionPage(page) {
			s.Entry.NextAttemptAt = row.NextAttemptAt
			s.subscriptionPage = true
		}
	}
	return nil
}

func sameRepeatTrigger(current, other Event) bool {
	stamp, _ := current.Data[subscriptionQueuedAt].(string)
	previous, _ := other.Data[subscriptionQueuedAt].(string)
	return current.Type == other.Type && current.Severity == other.Severity && stamp == previous
}

// A completed opening still owns its route for later reminders and closure.
// A worker in flight checks the same original timestamp before it can send.
func (s *ScheduleStep) knownOpening(row OutboxEntry, old, incoming Event,
	later []OutboxEntry) error {
	raw, _ := old.Data[subscriptionQueuedAt].(string)
	if raw == "" {
		return nil // Historical events without a queue timestamp.
	}
	queued, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return err
	}
	current, _ := incoming.Data[subscriptionQueuedAt].(string)
	now, err := time.Parse(time.RFC3339Nano, current)
	if err != nil {
		return err
	}
	switch row.Status {
	case "sent", "sending":
		var state subscriptionState
		if err := json.Unmarshal(s.State.Payload, &state); err != nil {
			return err
		}
		state.Data[subscriptionQueuedAt] = raw
		s.State.Payload, err = json.Marshal(state)
		if err != nil {
			return err
		}
		s.State.FirstSentAt, s.State.LastSentAt = row.NextAttemptAt, row.NextAttemptAt
		s.State.Reminders = 0
	case "cancelled", "pending":
		if now.Before(queued.Add(24 * time.Hour)) {
			return nil
		}
		s.State = cancelSubscriptionOpening(s.State, now)
	case "failed":
		s.State = cancelSubscriptionOpening(s.State, now)
	}
	candidate := s.Entry
	s.Entry, s.subscriptionPage = nil, false
	if row.Status == "sent" {
		return s.restoreReminders(old, later, candidate)
	}
	return nil
}

// Rows are newest first, bounded by the matching opening and close. Keep
// the opening's first delivery separate from later repeat releases. Only
// the newest reminder can still owe a retry when the source returns.
func (s *ScheduleStep) restoreReminders(opening Event, later []OutboxEntry,
	candidate *OutboxEntry) error {
	latest := true
	for _, row := range later {
		repeat, err := decodeEvent(row.Payload)
		if err != nil {
			return err
		}
		if repeat.Data["reminder"] != true || !sameRepeatTrigger(opening, repeat) ||
			!sameSubscriptionEpisode(opening, repeat) {
			continue
		}
		retry := latest && row.Attempts > 0 &&
			(row.Status == "cancelled" || row.Status == "pending")
		latest = false
		if retry {
			candidate.ID, candidate.Payload = row.ID, row.Payload
			row.NextAttemptAt = maxTime(candidate.NextAttemptAt, row.NextAttemptAt)
			candidate.NextAttemptAt = row.NextAttemptAt
			s.Entry, s.subscriptionPage = candidate, subscriptionPage(opening)
		} else if row.Status != "sent" && row.Status != "sending" {
			continue
		}
		s.State.Reminders++
		s.State.LastSentAt = maxTime(s.State.LastSentAt, row.NextAttemptAt)
	}
	return nil
}

// Compare creation instants in Go so equivalent UTC offsets still match.
// Match the finding ID as text to avoid rounding bigint values through JSON.
func findingHistory(ctx context.Context, tx pgx.Tx, e OutboxEntry, waiting bool) (
	[]OutboxEntry, error,
) {
	rows, err := tx.Query(ctx, `/* pg_sage */ SELECT id,status,next_attempt_at,payload,attempts
		FROM sage.notification_outbox
		WHERE database=$1 AND dedup_key=$2 AND channel_id=$3
		  AND event IN ('finding_opened','finding_resolved','finding_critical')
		  AND (NOT $4::boolean OR status IN ('pending','sending'))
		  AND ((payload #>> '{data,finding_id}') IS NOT DISTINCT FROM
		       ($5::jsonb #>> '{data,finding_id}')
		       OR ($6 AND status='pending' AND event='finding_opened'
		           AND payload->'data' ? 'subscription_queued_at'))
		ORDER BY id DESC FOR UPDATE`,
		e.Database, e.DedupKey, e.ChannelID, waiting, string(e.Payload),
		e.Event == "finding_resolved" && e.Status == "pending")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OutboxEntry, error) {
		var row OutboxEntry
		err := r.Scan(&row.ID, &row.Status, &row.NextAttemptAt, &row.Payload, &row.Attempts)
		return row, err
	})
}

func (m *MemoryStore) findingHistory(e OutboxEntry, waiting bool) ([]OutboxEntry, error) {
	var rows []OutboxEntry
	for _, row := range m.outbox {
		if row.ChannelID != e.ChannelID || row.Database != e.Database || row.DedupKey != e.DedupKey ||
			waiting && row.Status != "pending" && row.Status != "sending" {
			continue
		}
		switch row.Event {
		case "finding_opened", "finding_resolved", "finding_critical":
			rows = append(rows, row)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID > rows[j].ID })
	return rows, nil
}

// A pending or leased closure precedes even a trigger enqueued before
// that closure. Otherwise use release time and ID, as PostgreSQL does.
func (m *MemoryStore) earliestOpenings() map[StateKey]int {
	first := make(map[StateKey]int)
	for i, e := range m.outbox {
		key := StateKey{Database: e.Database, DedupKey: e.DedupKey, ChannelID: e.ChannelID}
		if e.Event == "finding_resolved" && (e.Status == "pending" || e.Status == "sending") {
			first[key] = i
			continue
		}
		if e.Status != "pending" || !queuedSubscription(e) {
			continue
		}
		if j, ok := first[key]; ok {
			earlier := m.outbox[j]
			if earlier.Event == "finding_resolved" || e.NextAttemptAt.After(earlier.NextAttemptAt) ||
				e.NextAttemptAt.Equal(earlier.NextAttemptAt) && e.ID > earlier.ID {
				continue
			}
		}
		first[key] = i
	}
	return first
}
