package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// These records exist only on this channel's state, never in its outgoing
// event. A later alias change carries forward every unexpired interruption.
type interruptedSubscription struct {
	OutboxID int64     `json:"outbox_id"`
	ID       int64     `json:"id"`
	Created  time.Time `json:"created"`
	Severity string    `json:"severity"`
	Queued   time.Time `json:"queued"`
	Reminder bool      `json:"reminder,omitempty"`
}

type subscriptionState struct {
	storedEvent
	Interrupted []interruptedSubscription `json:"interrupted_subscriptions,omitempty"`
}

func (v interruptedSubscription) severity() string {
	if v.Severity == "" {
		return "critical" // Earlier entries recorded only critical openings.
	}
	return v.Severity
}

func (v interruptedSubscription) matches(e Event, now time.Time) bool {
	r, valid := subscriptionStamp(e)
	return valid && v.ID == r.ID && v.Created.Equal(r.CreatedAt) &&
		v.severity() == e.Severity && now.Before(v.Queued.Add(24*time.Hour))
}

func interruptedOn(st *NotifyState, e Event, now time.Time) bool {
	var state subscriptionState
	if st == nil || json.Unmarshal(st.Payload, &state) != nil {
		return false
	}
	for _, v := range state.Interrupted {
		if v.matches(e, now) {
			return true
		}
	}
	return false
}

func interruptibleOpening(e Event) bool {
	category, _ := e.Data["category"].(string)
	return e.Type == "finding_opened" && !e.Resolve && e.Data["reminder"] != true &&
		(e.Severity == "warning" || e.Severity == "critical") && SubscriptionCategory(category)
}

// Keep an opening only when its pending entry is being replaced, or the
// worker itself confirms a cancellation before transport under this lock.
func (s *ScheduleStep) carrySubscriptions(cur *NotifyState,
	pending func() ([]OutboxEntry, error)) error {
	if s.returnClaim != nil {
		return s.interruptClaim(cur, *s.returnClaim)
	}
	if cur != nil && s.State != nil && !s.State.Open && (s.CancelPending || s.Closing) {
		return s.closeSubscription(cur, pending)
	}
	if cur == nil || s.State == nil || s.Entry == nil || s.subscriptionRepeat ||
		!queuedSubscription(*s.Entry) ||
		!s.CancelPending && !bytes.Contains(cur.Payload, []byte(`"interrupted_subscriptions"`)) {
		return nil
	}
	e, err := decodeEvent(s.Entry.Payload)
	if err != nil || !interruptibleOpening(e) {
		return err
	}
	var old subscriptionState
	if err := json.Unmarshal(cur.Payload, &old); err != nil {
		return err
	}
	next := subscriptionState{storedEvent: storedEvent(e), Interrupted: old.Interrupted}
	queued, _ := e.Data[subscriptionQueuedAt].(string)
	now, err := time.Parse(time.RFC3339Nano, queued)
	if err != nil {
		return err
	}
	// An ordinary source replay can arrive before the return scan. Include
	// matching pending attempts in the same decision as past interruptions.
	if s.CancelPending && interruptibleOpening(Event(old.storedEvent)) {
		if _, err := next.interruptPending(pending, now, false); err != nil {
			return err
		}
	}
	return s.resumeSubscription(next, now)
}

// Match before inserting an ordinary replay. The original outbox row
// remains authoritative for attempts, retry deadlines and terminal receipts.
func (s *ScheduleStep) resumeSubscription(next subscriptionState, now time.Time) error {
	e := Event(next.storedEvent)
	keep := next.Interrupted[:0]
	for _, v := range next.Interrupted {
		if !now.Before(v.Queued.Add(24 * time.Hour)) {
			continue
		}
		if !v.matches(e, now) {
			keep = append(keep, v)
			continue
		}
		if v.Reminder {
			// The opening was delivered. Let its receipt restore the actual
			// reminder row, including the retry deadline and attempt count.
			continue
		}
		e.Data[subscriptionQueuedAt] = v.Queued.UTC().Format(time.RFC3339Nano)
		payload, err := encodeEvent(e)
		if err != nil {
			return err
		}
		s.Entry.ID = v.OutboxID
		s.Entry.Payload, s.State.Payload = payload, payload
	}
	if len(keep) == 0 {
		return nil
	}
	next.Interrupted = keep
	payload, err := json.Marshal(next)
	s.State.Payload = payload
	return err
}

func (s *subscriptionState) interruptPending(pending func() ([]OutboxEntry, error),
	now time.Time, closing bool) (bool, error) {
	rows, err := pending()
	if err != nil {
		return false, err
	}
	var own bool
	for _, row := range rows {
		if row.Payload == nil {
			continue
		}
		e, err := decodeEvent(row.Payload)
		if err != nil {
			return false, err
		}
		if sameSubscriptionEpisode(Event(s.storedEvent), e) {
			own = true
			if closing || s.Severity != e.Severity {
				continue // A close or escalation retires the earlier trigger.
			}
		}
		s.remember(row, e, now)
	}
	return own, nil
}

func queuedSubscription(row OutboxEntry) bool {
	return row.Event == "finding_opened" &&
		bytes.Contains(row.Payload, []byte(`"subscription_queued_at"`))
}

// The returned lease and this state are committed together. An earlier
// lease may still acknowledge the same entry, superseding the interruption.
func (s *ScheduleStep) interruptClaim(cur *NotifyState, row OutboxEntry) error {
	if row.Status != "cancelled" || cur == nil || len(cur.Payload) == 0 || !queuedSubscription(row) {
		return nil
	}
	var state subscriptionState
	if err := json.Unmarshal(cur.Payload, &state); err != nil {
		return err
	}
	e, err := decodeEvent(row.Payload)
	if err != nil {
		return err
	}
	if s.State == nil && sameSubscriptionEpisode(Event(state.storedEvent), e) {
		return nil // A concurrent close or escalation of this same finding wins.
	}
	before := len(state.Interrupted)
	// A displaced lookup can owe backoff beyond expiry. The return scan
	// decides eligibility against the observation clock, never that deadline.
	at := time.Time{}
	if s.State != nil {
		at = s.State.ResolvedAt
	}
	state.remember(row, e, at)
	if len(state.Interrupted) == before {
		return nil
	}
	if s.State == nil {
		next := *cur
		s.State = &next
	}
	payload, err := json.Marshal(state)
	s.State.Payload = payload
	return err
}

func (s *subscriptionState) remember(row OutboxEntry, e Event, now time.Time) {
	retry := row.Attempts > 0 && e.Data["reminder"] == true && subscriptionPage(e)
	r, ok := subscriptionStamp(e)
	raw, _ := e.Data[subscriptionQueuedAt].(string)
	at, err := time.Parse(time.RFC3339Nano, raw)
	if !ok || (!interruptibleOpening(e) && !retry) || err != nil ||
		!now.Before(at.Add(24*time.Hour)) {
		return
	}
	for _, held := range s.Interrupted {
		if held.matches(e, now) {
			return
		}
	}
	s.Interrupted = append(s.Interrupted, interruptedSubscription{
		OutboxID: row.ID, ID: r.ID, Created: r.CreatedAt, Severity: e.Severity,
		Queued: at, Reminder: retry,
	})
}

// A failed transport can return an older trigger to pending while another
// opening is already waiting. Capture exactly the rows the update cancels.
func (s *ScheduleStep) cancelSubscriptions(ctx context.Context, tx pgx.Tx, key StateKey) (
	[]OutboxEntry, error,
) {
	const q = `WITH cancelled AS (` + cancelPendingSQL + `
		RETURNING id,event,payload,attempts)
		SELECT id,payload,attempts FROM cancelled WHERE event='finding_opened'`
	rows, err := tx.Query(ctx, q, key.Database, key.DedupKey, key.ChannelID)
	if err != nil {
		return nil, err
	}
	s.CancelPending = false // applyStep must not cancel rows a second time.
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (OutboxEntry, error) {
		var row OutboxEntry
		err := r.Scan(&row.ID, &row.Payload, &row.Attempts)
		return row, err
	})
}

func (m *MemoryStore) pendingSubscriptions(key StateKey) ([]OutboxEntry, error) {
	var pending []OutboxEntry
	for _, row := range m.outbox {
		if row.Status == "pending" && row.Event == "finding_opened" && row.ChannelID == key.ChannelID &&
			row.Database == key.Database && row.DedupKey == key.DedupKey {
			pending = append(pending, row)
		}
	}
	return pending, nil
}
