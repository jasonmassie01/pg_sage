package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Only states for the active alias can have an interrupted route. No scan
// of delivery history or retained outbox rows is needed, even after restart.
type interruptedRoutes interface {
	interruptedFor(context.Context, string) ([]NotifyState, error)
}

func (s *PoolStore) interruptedFor(ctx context.Context, db string) ([]NotifyState, error) {
	if s.pool == nil {
		return nil, errors.New("notification pool is unavailable")
	}
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()
	rows, err := s.pool.Query(ctx, `/* pg_sage */ SELECT dedup_key,channel_id,payload
		FROM sage.notification_state WHERE database=$1 AND payload ? 'interrupted_subscriptions'
		ORDER BY dedup_key,channel_id`, db)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (NotifyState, error) {
		st := NotifyState{Key: StateKey{Database: db}}
		err := row.Scan(&st.Key.DedupKey, &st.Key.ChannelID, &st.Payload)
		return st, err
	})
}

func (m *MemoryStore) interruptedFor(_ context.Context, db string) ([]NotifyState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []NotifyState
	for key, st := range m.states {
		if key.Database == db && bytes.Contains(st.Payload, []byte(`"interrupted_subscriptions"`)) {
			out = append(out, st)
		}
	}
	return out, nil
}

// ResumeSubscriptionOpenings runs after the ordinary relay, including its
// activation pass. Only successful findings from this review can qualify.
// Read each affected key and severity once across all of its channels.
func (d *Dispatcher) ResumeSubscriptionOpenings(ctx context.Context, db string,
	pool *pgxpool.Pool, current map[string][]string) error {
	store, ok := d.outbox.(interruptedRoutes)
	v, _ := d.subscriptionSources.Load(db)
	src, _ := v.(*subscriptionSource)
	if !ok || len(current) == 0 || src == nil || src.pool != pool || src.ctx.Err() != nil {
		return nil
	}
	states, err := store.interruptedFor(ctx, db)
	if err != nil {
		return fmt.Errorf("check interrupted subscription openings: %w", err)
	}
	events, result := src.returningOpenings(ctx, states, current, d.clock())
	for _, e := range events {
		active, _ := d.subscriptionSources.Load(db)
		if active != src || src.ctx.Err() != nil || ctx.Err() != nil {
			break
		}
		if len(e.OnlyChannels) == 0 {
			continue
		}
		sent, err := d.Submit(ctx, e)
		result = errors.Join(result, err)
		if n := sent.Refused + sent.Failed; n != 0 {
			result = errors.Join(result, fmt.Errorf("resume subscription opening: %d failed routes", n))
		}
	}
	return result
}

type interruptedKey struct {
	dedup, severity string
}

func (src *subscriptionSource) returningOpenings(ctx context.Context, states []NotifyState,
	current map[string][]string, now time.Time) (map[interruptedKey]Event, error) {
	events := map[interruptedKey]Event{}
	var result error
	for _, st := range states {
		var state subscriptionState
		if err := json.Unmarshal(st.Payload, &state); err != nil {
			result = errors.Join(result, fmt.Errorf("decode interrupted subscription: %w", err))
			continue
		}
		for _, held := range state.Interrupted {
			if !now.Before(held.Queued.Add(24 * time.Hour)) {
				continue
			}
			key := interruptedKey{st.Key.DedupKey, held.severity()}
			if key.severity != "warning" && key.severity != "critical" {
				continue
			}
			e, known := events[key]
			if !known {
				var err error
				e, err = src.returningOpening(ctx, st.Key, Event(state.storedEvent),
					key.severity, current)
				events[key] = e
				result = errors.Join(result, err)
			}
			if e.OnlyChannels != nil && held.matches(e, now) {
				e.OnlyChannels[st.Key.ChannelID] = true
			}
		}
	}
	return events, result
}

func (src *subscriptionSource) returningOpening(ctx context.Context, key StateKey, e Event,
	severity string, current map[string][]string) (Event, error) {
	category, _ := e.Data["category"].(string)
	object, _ := e.Data["object"].(string)
	if !slices.Contains(current[category], object) || !SubscriptionCategory(category) ||
		key.Database != eventDatabase(e) || e.DedupKey != key.DedupKey ||
		e.DedupKey != findingAlertKey(key.Database, category, object) {
		return Event{}, nil
	}
	r, err := ReadCurrentSubscription(ctx, src.pool, category, object, severity, src.cadence)
	if errors.Is(err, pgx.ErrNoRows) {
		return Event{}, nil
	}
	if err != nil || !r.Verified {
		return Event{}, err
	}
	e.Type, e.Severity = "finding_opened", severity
	e = r.alert(e, category, object)
	e.Data["finding_id"] = strconv.FormatInt(r.ID, 10)
	e.Data["finding_created_at"] = r.CreatedAt.UTC().Format(time.RFC3339Nano)
	e.returningSubscription = true
	e.OnlyChannels = make(map[int]bool)
	return e, nil
}
