package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// A reclaimed reminder can be cancelled before its first sender reports
// a retryable failure. Record that interruption with the actual attempt.
// A terminal receipt instead discharges only the matching outbox ID.
func interruptedReceipt(cur *NotifyState, row OutboxEntry, o AttemptOutcome) (*NotifyState, error) {
	if cur == nil || len(cur.Payload) == 0 {
		return nil, nil
	}
	var state subscriptionState
	if err := json.Unmarshal(cur.Payload, &state); err != nil {
		return nil, err
	}
	n := len(state.Interrupted)
	if o.Status == "cancelled" {
		if row.Attempts != 0 || o.Attempts == 0 {
			return nil, nil
		}
		e, err := decodeEvent(row.Payload)
		if err != nil {
			return nil, err
		}
		if e.Data["reminder"] != true || sameSubscriptionEpisode(Event(state.storedEvent), e) {
			return nil, nil
		}
		row.Attempts = o.Attempts
		state.remember(row, e, time.Time{})
	} else {
		state.Interrupted = slices.DeleteFunc(state.Interrupted, func(v interruptedSubscription) bool {
			return v.OutboxID == row.ID
		})
	}
	if len(state.Interrupted) == n {
		return nil, nil
	}
	next := *cur
	payload, err := json.Marshal(state)
	next.Payload = payload
	return &next, err
}

// The store mutex already protects the matching receipt and route.
func (m *MemoryStore) applyInterruptedReceipt(e OutboxEntry, o AttemptOutcome) error {
	key := StateKey{Database: e.Database, DedupKey: e.DedupKey, ChannelID: e.ChannelID}
	cur := m.states[key]
	next, err := interruptedReceipt(&cur, e, o)
	if err != nil {
		return fmt.Errorf("update interrupted subscription %d: %w", e.ID, err)
	}
	if next != nil {
		m.states[key] = *next
	}
	return nil
}

// Terminal outcomes survive older retries. A delayed retry updates the
// budget of an interrupted row without making it eligible under a new alias.
func reconcileSubscription(old OutboxEntry, o *AttemptOutcome) bool {
	if old.Status == "sent" || old.Status == "failed" && o.Status != "sent" {
		return false
	}
	if o.Status == "pending" {
		// A delayed failure cannot release a different worker's live claim.
		// An interrupted row without a live claim still needs its retry time.
		if old.Status == "sending" && !o.claimedUntil.IsZero() &&
			!o.claimedUntil.Equal(old.claimedUntil) {
			return false
		}
		o.Attempts = max(old.Attempts, o.Attempts)
		o.NextAttemptAt = maxTime(old.NextAttemptAt, o.NextAttemptAt)
		if old.Status == "cancelled" {
			o.Status = "cancelled"
		}
	}
	return true
}

// Read the immutable route first, then use Schedule's channel-before-row
// lock order. The opening could have resumed while we waited for that lock.
func lockReceipt(ctx context.Context, tx pgx.Tx, id int64) (StateKey, OutboxEntry, error) {
	var key StateKey
	old := OutboxEntry{ID: id}
	err := tx.QueryRow(ctx, `/* pg_sage */ SELECT database,dedup_key,channel_id
		FROM sage.notification_outbox WHERE id=$1`, id).
		Scan(&key.Database, &key.DedupKey, &key.ChannelID)
	if errors.Is(err, pgx.ErrNoRows) {
		return key, old, errors.New("entry not found")
	}
	if err != nil {
		return key, old, err
	}
	if err := lockState(ctx, tx, key); err != nil {
		return key, old, err
	}
	var until *time.Time
	err = tx.QueryRow(ctx, `/* pg_sage */ SELECT status,attempts,next_attempt_at,claimed_until,payload
		FROM sage.notification_outbox WHERE id=$1 FOR UPDATE`, id).
		Scan(&old.Status, &old.Attempts, &old.NextAttemptAt, &until, &old.Payload)
	if until != nil {
		old.claimedUntil = *until
	}
	return key, old, err
}

func (s *PoolStore) finishLateReceipt(ctx context.Context, id int64, o AttemptOutcome) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		key, old, err := lockReceipt(ctx, tx, id)
		if err != nil || !reconcileSubscription(old, &o) {
			return err
		}
		tag, err := tx.Exec(ctx, finishAttemptSQL, id, o.Status, o.Attempts, o.NextAttemptAt, o.LastError)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("entry missing during acknowledgement")
		}
		if old.Status != "cancelled" {
			return nil
		}
		cur, err := readState(ctx, tx, key)
		if err != nil {
			return err
		}
		next, err := interruptedReceipt(cur, old, o)
		if err != nil {
			return err
		}
		return applyStep(ctx, tx, key, ScheduleStep{State: next})
	})
	if err != nil {
		return fmt.Errorf("finish notification %d: %w", id, err)
	}
	return nil
}
