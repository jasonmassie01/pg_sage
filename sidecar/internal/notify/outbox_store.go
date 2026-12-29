package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/pg-sage/sidecar/internal/card"
	"time"
)

// OutboxEntry is one queued delivery (sage.notification_outbox).
type OutboxEntry struct {
	ID            int64
	Database      string
	DedupKey      string
	ChannelID     int
	Event         string
	Payload       []byte
	Attempts      int
	NextAttemptAt time.Time
	claimedUntil  time.Time
	// Status is pending, sending (claimed), sent, failed or cancelled.
	Status    string
	LastError string
}

func (e OutboxEntry) leaseExpired(now time.Time) bool {
	return !e.claimedUntil.IsZero() && !now.Before(e.claimedUntil)
}

// An inactive receiver can acknowledge a close locally. Record that
// decision as terminal in the same transaction, never as pending work.
func (e *OutboxEntry) insertStatus() string {
	if e == nil {
		return ""
	}
	if e.Event == "finding_resolved" && e.Status == "cancelled" {
		return "cancelled"
	}
	return "pending"
}

// AttemptOutcome is what one delivery attempt leaves on its entry.
type AttemptOutcome struct {
	Status        string // sent, pending (retry) or failed
	Attempts      int
	NextAttemptAt time.Time
	LastError     string
	claimedUntil  time.Time // lease that observed a retryable delivery failure
}

// ScheduleStep is what a schedule decision writes, atomically: the
// channel's next state (nil leaves it), the entry to queue (nil: none)
// and whether the key's pending entries are cancelled first.
type ScheduleStep struct {
	Closing bool
	State   *NotifyState
	Entry   *OutboxEntry
	// Cancel replaceable triggers. An accepted finding_resolved is always owed.
	CancelPending bool
	// An otherwise silent withdrawal may still owe an earlier recipient a close.
	recovery *OutboxEntry
	// A cancelled future send is not evidence for the next cooldown.
	restoreCooldown bool
	// Bring an unsent closure forward to this page's deadline.
	subscriptionPage bool
	// A subscription trigger can wait across several repeat intervals.
	subscriptionRepeat bool
	// Return this leased trigger to the queue under the same lock as a close.
	returnClaim *OutboxEntry
	// A prior worker may have completed this notice before transport.
	confirm *outboxClaim
}

// Advance the repeat clock without counting or queuing a second page.
// The existing opening will carry the latest evidence when it can send.
func (s *ScheduleStep) skipRepeat() {
	s.Entry = nil
	s.subscriptionPage = false
	s.State.Reminders--
}

// ReminderCursor identifies one row in delivery order, without keeping
// the alert payload or treating an unread recipient as notified.
type ReminderCursor struct {
	At  time.Time
	Key StateKey
}

func reminderPosition(st NotifyState) ReminderCursor {
	return ReminderCursor{At: st.LastSentAt, Key: st.Key}
}

func (c ReminderCursor) before(d ReminderCursor) bool {
	switch {
	case !c.At.Equal(d.At):
		return c.At.Before(d.At)
	case c.Key.ChannelID != d.Key.ChannelID:
		return c.Key.ChannelID < d.Key.ChannelID
	case c.Key.Database != d.Key.Database:
		return c.Key.Database < d.Key.Database
	default:
		return c.Key.DedupKey < d.Key.DedupKey
	}
}

// OutboxStore keeps the outbox and the per-channel alert state. In fleet
// and meta-DB mode it is the control pool, like the rules (alerting-06).
type OutboxStore interface {
	// Schedule runs fn on key's current state (nil when none) while no
	// other Schedule of key can run, then writes its step. It reports
	// whether an entry was queued.
	Schedule(ctx context.Context, key StateKey,
		fn func(cur *NotifyState) ScheduleStep) (bool, error)
	// Enqueue queues an entry that keeps no state.
	Enqueue(ctx context.Context, e OutboxEntry) error
	// ClaimDue leases up to limit entries due at now to this caller.
	ClaimDue(ctx context.Context, now time.Time, limit int) ([]OutboxEntry, error)
	// FinishAttempt records one attempt's outcome and ends the lease.
	FinishAttempt(ctx context.Context, id int64, o AttemptOutcome) error
	// DueReminders lists, oldest first, the open states whose severity has
	// a cutoff and that were last delivered at or before it. A severity
	// without a cutoff never reminds. An optional cursor resumes after
	// the last examined state, breaking ties by channel, database and key.
	DueReminders(ctx context.Context, cutoffs map[string]time.Time,
		limit int, after ...ReminderCursor) ([]NotifyState, error)
	// PurgeOutbox deletes finished entries and closed states older than before.
	PurgeOutbox(ctx context.Context, before time.Time) error
}

// Store is everything the dispatcher reads and writes: rules, channels,
// the delivery log, the outbox and the alert state.
type Store interface {
	RuleStore
	DeliveryRecorder
	OutboxStore
}

// storedEvent is an Event as it is kept in the outbox and in the state.
type storedEvent struct {
	sentAt       time.Time      // unexported and reset on every round trip
	Card         *card.Card     `json:"card,omitempty"`
	Type         string         `json:"type"`
	Severity     string         `json:"severity"`
	Subject      string         `json:"subject"`
	Body         string         `json:"body,omitempty"`
	Data         map[string]any `json:"data,omitempty"`
	DedupKey     string         `json:"dedup_key,omitempty"`
	Resolve      bool           `json:"resolve,omitempty"`
	RefID        string         `json:"ref_id,omitempty"`
	SkipChannels map[int]bool   `json:"-"`
	OnlyChannels map[int]bool   `json:"-"`
	// Match the transient fields on Event, which are never serialized.
	returningSubscription bool
}

func encodeEvent(e Event) ([]byte, error) {
	b, err := json.Marshal(storedEvent(e))
	if err != nil {
		return nil, fmt.Errorf("encode %s event: %w", e.Type, err)
	}
	return b, nil
}

func decodeEvent(b []byte) (Event, error) {
	var s storedEvent
	if err := json.Unmarshal(b, &s); err != nil {
		return Event{}, fmt.Errorf("decode stored event: %w", err)
	}
	return Event(s), nil
}

// syncOnlyData are Data keys holding typed values (card references,
// tokens, reply ids) that do not survive the outbox's JSON: an event
// carrying one is delivered at once, as before.
var syncOnlyData = []string{dataApprovalCard, dataFactCard, DataCardToken, DataFactToken,
	dataPlanCard, DataPlanToken, DataReplyTo}

// queueable reports whether evt may wait in the outbox.
func queueable(evt Event) bool {
	return !syncEvents[evt.Type] && !carriesSyncData(evt)
}

// carriesSyncData reports whether evt holds a typed value the outbox
// cannot keep (a card reference, a token, a reply id).
func carriesSyncData(evt Event) bool {
	for _, k := range syncOnlyData {
		if _, ok := evt.Data[k]; ok {
			return true
		}
	}
	return false
}

// eventDatabase is the database an event concerns, "" when none.
func eventDatabase(evt Event) string {
	db, ok := evt.Data["database"]
	if !ok || db == nil {
		return ""
	}
	return fmt.Sprintf("%v", db)
}
