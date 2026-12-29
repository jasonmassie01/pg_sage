package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// A close can retire a deferred warning without queuing a message. A
// different subscriber's pending transport retry still belongs to its row.
func (s *ScheduleStep) closeSubscription(cur *NotifyState,
	pending func() ([]OutboxEntry, error)) error {
	if !bytes.Contains(cur.Payload, []byte(`"subscription_queued_at"`)) {
		return nil
	}
	var state subscriptionState
	if err := json.Unmarshal(cur.Payload, &state); err != nil {
		return err
	}
	if !interruptibleOpening(Event(state.storedEvent)) {
		return nil
	}
	s.CancelPending, s.preserveClosures = true, true
	rows, err := pending()
	if err != nil {
		return err
	}
	var own bool
	for _, row := range rows {
		e, err := decodeEvent(row.Payload)
		if err != nil {
			return err
		}
		if sameSubscriptionEpisode(Event(state.storedEvent), e) {
			own = true
			continue
		}
		// The close can itself be deferred. Use the next review's clock
		// to exclude expired openings, never a future release time.
		if err := state.interrupt(row, time.Time{}, false); err != nil {
			return err
		}
	}
	if own && s.Closing && s.Entry != nil {
		if err := combinedClose(s); err != nil {
			return err
		}
	}
	s.Closing = false // The opening and closure were reconciled together.
	s.State.Payload, err = json.Marshal(state)
	return err
}

func resumedOpening(row OutboxEntry) bool {
	return row.Event == "finding_opened" &&
		bytes.Contains(row.Payload, []byte(`"subscription_resumed"`))
}

// A new policy release replaces an evidence hold. A transport retry must
// additionally wait for the deadline already recorded on the original row.
func reactivateOpening(ctx context.Context, tx pgx.Tx, e OutboxEntry) error {
	tag, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.notification_outbox
		SET status='pending', payload=$5, claimed_until=NULL,
		    next_attempt_at=CASE WHEN attempts>0 THEN greatest(next_attempt_at,$6::timestamptz)
		                         ELSE $6::timestamptz END
		WHERE id=$1 AND database=$2 AND dedup_key=$3 AND channel_id=$4
		  AND event='finding_opened' AND status IN ('cancelled','pending')`,
		e.ID, e.Database, e.DedupKey, e.ChannelID, string(e.Payload), e.NextAttemptAt)
	if err != nil {
		return fmt.Errorf("resume subscription opening %d: %w", e.ID, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("subscription opening %d is no longer resumable", e.ID)
	}
	return nil
}

func (m *MemoryStore) prepareResumption(e *OutboxEntry) (int, error) {
	if e == nil || e.ID == 0 || !resumedOpening(*e) {
		return -1, nil
	}
	for i, old := range m.outbox {
		if old.ID != e.ID || old.Database != e.Database || old.DedupKey != e.DedupKey ||
			old.ChannelID != e.ChannelID || old.Event != "finding_opened" ||
			(old.Status != "cancelled" && old.Status != "pending") {
			continue
		}
		e.Attempts, e.LastError = old.Attempts, old.LastError
		if old.Attempts > 0 {
			e.NextAttemptAt = maxTime(e.NextAttemptAt, old.NextAttemptAt)
		}
		return i, nil
	}
	return -1, fmt.Errorf("subscription opening %d is no longer resumable", e.ID)
}

// A result for an older lease may have completed this row after the new
// claim. Check before transport, while scheduling still holds the route.
type openingClaim struct {
	id     int64
	until  time.Time
	status *string
}

func confirmResumedClaim(row OutboxEntry, status *string) ScheduleStep {
	if !resumedOpening(row) {
		return ScheduleStep{}
	}
	return ScheduleStep{confirm: &openingClaim{row.ID, row.claimedUntil, status}}
}

func (c *openingClaim) check(ctx context.Context, tx pgx.Tx) error {
	var active bool
	err := tx.QueryRow(ctx, `/* pg_sage */
		SELECT status='sending' AND claimed_until IS NOT DISTINCT FROM $2::timestamptz
		FROM sage.notification_outbox WHERE id=$1 FOR UPDATE`, c.id, c.until).Scan(&active)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("check resumed subscription opening %d: %w", c.id, err)
	}
	if !active {
		*c.status = "cancelled"
	}
	return nil
}

func (c *openingClaim) checkMemory(m *MemoryStore) {
	for _, e := range m.outbox {
		if e.ID == c.id && e.Status == "sending" {
			return
		}
	}
	*c.status = "cancelled"
}
