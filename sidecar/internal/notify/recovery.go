package notify

import (
	"context"
	"time"
)

// Only a failed plan reversal stamped by its monitored database participates
// in replay. These are identifiers, never an approval token or an action.
const (
	DataRecoveryTicket = "recovery_ticket"
	DataRecoveryUntil  = "recovery_until"
)

func recoveryPage(evt Event) bool {
	_, ticket := evt.Data[DataRecoveryTicket]
	_, expiry := evt.Data[DataRecoveryUntil]
	return (ticket || expiry) && evt.Type == "action_failed" && evt.Data[DataRollbackFailed] == true &&
		evt.Data[DataPlanRecovery] == "failed"
}

// scheduleRecovery commits the marker with the entry. A closed marker has
// no reminders. Its seven-day retention exceeds the one-day replay window.
func (d *Dispatcher) scheduleRecovery(ctx context.Context, key StateKey, entry OutboxEntry,
	now time.Time, res *DispatchResult) {
	queued, err := d.outbox.Schedule(ctx, key, func(cur *NotifyState) ScheduleStep {
		if cur != nil {
			return ScheduleStep{}
		}
		return ScheduleStep{Entry: &entry, State: &NotifyState{
			Key: key, FirstSentAt: now, LastSentAt: now, Severity: "critical"}}
	})
	switch {
	case err != nil:
		res.Refused++
		d.logFn("ERROR", "could not schedule recovery page for channel %d", key.ChannelID)
	case queued:
		res.Enqueued++
	default:
		res.Suppressed++
	}
}

type recoverySource struct {
	ctx   context.Context
	check func(context.Context, string) (bool, error)
}

// BindPlanRecovery registers the monitored database behind the shared control
// dispatcher. A replacement supersedes the previous binding without waiting
// for cleanup. Returns nil for a synchronous dispatcher, which must not replay.
func (d *Dispatcher) BindPlanRecovery(ctx context.Context, db string,
	check func(context.Context, string) (bool, error)) func() bool {
	if d.outbox == nil || ctx == nil || ctx.Err() != nil || db == "" || check == nil {
		return nil
	}
	src := &recoverySource{ctx: ctx, check: check}
	d.recoverySources.Store(db, src)
	context.AfterFunc(ctx, func() { d.recoverySources.CompareAndDelete(db, src) })
	return func() bool {
		current, _ := d.recoverySources.Load(db)
		return ctx.Err() == nil && current == src
	}
}

// recoveryStatus runs after the queue claim and channel lookup, with no locks
// or control connection held. A worker can start draining before the database
// is registered. In that case wait without using up transport attempts.
func (d *Dispatcher) recoveryStatus(ctx context.Context, e OutboxEntry, evt Event) string {
	raw, _ := evt.Data[DataRecoveryUntil].(string)
	until, err := time.Parse(time.RFC3339Nano, raw)
	ticket, _ := evt.Data[DataRecoveryTicket].(string)
	if err != nil || !d.clock().Before(until) || ticket == "" ||
		eventDatabase(evt) != e.Database || evt.DedupKey != e.DedupKey {
		return "cancelled"
	}
	v, _ := d.recoverySources.Load(e.Database)
	src, ok := v.(*recoverySource)
	if !ok || src.ctx.Err() != nil {
		return "pending"
	}
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	active, err := src.check(qctx, ticket)
	current, _ := d.recoverySources.Load(e.Database)
	if err != nil || current != src || src.ctx.Err() != nil || qctx.Err() != nil {
		return "pending"
	}
	if !active || !d.clock().Before(until) {
		return "cancelled"
	}
	return ""
}

func (d *Dispatcher) holdRecovery(ctx context.Context, e OutboxEntry, status string) string {
	o := AttemptOutcome{Status: status, Attempts: e.Attempts, NextAttemptAt: d.clock()}
	if status == "pending" {
		o.NextAttemptAt = o.NextAttemptAt.Add(30 * time.Second)
		o.LastError = "waiting for the current database to confirm the failed rollback"
	}
	if err := d.outbox.FinishAttempt(ctx, e.ID, o); err != nil {
		d.logFn("ERROR", "could not record recovery page status %s for entry %d", status, e.ID)
		return "failed"
	}
	return status
}
