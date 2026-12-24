package notify

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// InitialStatus is built on demand, not for every outbox iteration.
// Only confirmed, urgent problems become open notification states.
type InitialStatus struct {
	Databases []string
	Open      []Event
	Partial   bool
}

func summaryMessage(s InitialStatus) Event {
	names := map[string]any{}
	for _, name := range s.Databases {
		names[name] = true
	}
	db := "all"
	if len(s.Databases) == 1 {
		db = s.Databases[0]
	}
	body := []string{"pg_sage is connected to this channel."}
	if len(s.Open) > 0 {
		body = append(body, "Act now")
		for _, e := range s.Open[:min(5, len(s.Open))] {
			title := e.Subject
			if e.Card != nil {
				title = e.Card.Title
			}
			body = append(body, eventDatabase(e)+" · "+TruncateRunes(title, 160))
		}
		if len(s.Open) > 5 {
			body = append(body, fmt.Sprintf("and %d more", len(s.Open)-5))
		}
	} else if !s.Partial {
		body = append(body, "No open issues need action right now.")
	}
	if s.Partial {
		body = append(body, "pg_sage is still waiting for some checks.")
	}
	return Event{Type: "summary", Severity: "info", Subject: "Your first update from pg_sage",
		Body: strings.Join(body, "\n"), Data: map[string]any{"database": db, "summary_names": names}}
}

type summaryTarget struct {
	id        int
	kind      string
	databases []string
	waiting   bool
}

const needsSummary = `enabled AND summary_sent_at IS NULL
 AND EXISTS(SELECT 1 FROM sage.notification_rules r
 WHERE r.channel_id=c.id AND r.delivery_class='page' AND r.enabled)`

func (s *PoolStore) targets(ctx context.Context) ([]summaryTarget, error) {
	rows, err := s.pool.Query(ctx, `/* pg_sage */ SELECT id,type,databases,summary_waiting
 FROM sage.notification_channels c WHERE `+needsSummary+`
 ORDER BY summary_waiting,id LIMIT 32`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []summaryTarget
	for rows.Next() {
		var target summaryTarget
		if err := rows.Scan(&target.id, &target.kind, &target.databases, &target.waiting); err != nil {
			return nil, err
		}
		list = append(list, target)
	}
	return list, rows.Err()
}

type SnapshotFunc func(context.Context, []string) InitialStatus

// RunSummaries uses the control pool after all runtimes are registered.
// No database reads on the monitored servers unless a new channel needs them.
func (s *PoolStore) RunSummaries(ctx context.Context, read SnapshotFunc, warn func(int)) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			targets, err := s.targets(ctx)
			if err != nil {
				if ctx.Err() == nil {
					warn(0)
				}
				continue
			}
			for _, t := range targets {
				status := read(ctx, t.databases)
				if err := s.queueSummary(ctx, t, status, time.Now().UTC()); err != nil && ctx.Err() == nil {
					warn(t.id)
				}
			}
		}
	}
}

func (s *PoolStore) queueSummary(ctx context.Context, t summaryTarget, v InitialStatus, now time.Time) error {
	if v.Partial && t.waiting {
		return nil
	}
	qctx, cancel := s.withTimeout(ctx)
	defer cancel()
	tx, err := s.pool.Begin(qctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// Reject a stale snapshot after an edit or concurrent claim. Until the
	// first full check, send a single incomplete note and retain the claim.
	tag, err := tx.Exec(qctx, `/* pg_sage */ UPDATE sage.notification_channels c
 SET summary_sent_at=CASE WHEN $4 THEN NULL ELSE now() END,summary_waiting=$4
 WHERE c.id=$1 AND c.databases=$2 AND c.type=$3 AND (NOT $4 OR NOT c.summary_waiting)
 AND `+needsSummary, t.id, t.databases, t.kind, v.Partial)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	pager := slices.Contains(digestRuleExcludedTypes, t.kind)
	for _, e := range v.Open {
		if _, ok := channelEvent(Channel{Databases: t.databases}, e); !ok {
			return fmt.Errorf("invalid summary scope")
		}
		if err := seedOpen(qctx, tx, t.id, e, pager, now); err != nil {
			return err
		}
	}
	if !pager {
		message := summaryMessage(v)
		if _, ok := channelEvent(Channel{Databases: t.databases}, message); !ok {
			return fmt.Errorf("invalid channel scope")
		}
		payload, err := encodeEvent(message)
		if err != nil {
			return err
		}
		err = insertEntry(qctx, tx, OutboxEntry{Event: message.Type, ChannelID: t.id,
			Database: eventDatabase(message), DedupKey: "summary", Payload: payload, NextAttemptAt: now})
		if err != nil {
			return err
		}
	}
	return tx.Commit(qctx)
}

func seedOpen(ctx context.Context, tx pgx.Tx, id int, e Event, pager bool, now time.Time) error {
	key := StateKey{Database: eventDatabase(e), DedupKey: EventDedupKey(e), ChannelID: id}
	if !tracked(e) || e.Resolve || e.Severity != "critical" || key.Database == "" {
		return fmt.Errorf("not an open issue")
	}
	if err := lockState(ctx, tx, key); err != nil {
		return err
	}
	existing, err := readState(ctx, tx, key)
	if err != nil || existing != nil {
		return err
	}
	payload, err := encodeEvent(e)
	if err != nil {
		return err
	}
	step := ScheduleStep{State: &NotifyState{Key: key, Open: true, Severity: e.Severity,
		FirstSentAt: now, LastSentAt: now, Payload: payload}}
	if pager {
		step.Entry = &OutboxEntry{Event: e.Type, ChannelID: id, Database: key.Database,
			DedupKey: key.DedupKey, Payload: payload, NextAttemptAt: now}
	}
	return applyStep(ctx, tx, key, step)
}
