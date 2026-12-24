package briefing

import (
	"context"
	"errors"
	"time"

	"github.com/pg-sage/sidecar/internal/ledger"
	"github.com/pg-sage/sidecar/internal/outcomes"
)

// Gathering the digest (ux-02b): the window's outcome ledger rows and the
// open held-back decisions are read from the database's pg_sage schema,
// and the inbox counts from the counter the sidecar wires (ux-01a). A
// source that cannot be read is a gap in the digest, never a zero.

// digestSourceTimeout bounds each source read.
const digestSourceTimeout = 10 * time.Second

// InboxCounter counts what waits for a person on one database.
type InboxCounter func(ctx context.Context, database string) (InboxCounts, error)

// WithInboxCounter makes the digest's Needs you section read f.
func (w *Worker) WithInboxCounter(f InboxCounter) *Worker {
	w.inbox = f
	return w
}

// The digest is always derived from measured counts. The legacy mode
// flag remains accepted by callers replaying stored windows.
func (w *Worker) buildDigest(ctx context.Context, win Window, _ bool) *Digest {
	d := BuildDigest(w.gatherDigest(ctx, win))
	return &d
}

func (w *Worker) gatherDigest(ctx context.Context, win Window) DigestInput {
	in := DigestInput{Database: w.database, Window: win,
		DBAHourRateUSD: w.settings().cfg.DBAHourRateUSD}
	if w.pool == nil {
		err := errors.New("no database pool")
		in.OutcomesErr, in.HeldBackErr = err, err
	} else {
		w.readDigestActivity(ctx, &in)
		in.HeldBack, in.HeldBackLowerBound, in.HeldBackErr = w.readHeldBack(ctx)
	}
	in.Inbox, in.InboxErr = w.readInbox(ctx)
	in.GateNotes, in.GateNotesErr = w.readGate(ctx, win)
	return in
}

// Use the same bounded decision stream as the Inbox instead of a second
// execution scan. Execution accounting and updates to older actions are
// disjoint. Both use the briefing's (previous, current] window.
func (w *Worker) readDigestActivity(ctx context.Context, in *DigestInput) {
	rctx, cancel := context.WithTimeout(ctx, digestSourceTimeout)
	defer cancel()
	win := in.Window
	feed, err := outcomes.ReadActivity(rctx, w.pool, w.database, outcomes.ActivityQuery{
		After: win.Start, Now: win.End, Limit: outcomes.MaxLimit})
	if err != nil {
		w.logFn("WARN", "briefing: digest: %v", err)
		in.OutcomesErr = err
		return
	}
	in.Outcomes.Truncated = feed.Truncated
	in.TimingUncertain = feed.Coverage.Missed
	for _, update := range digestActivityRows(feed, win) {
		if update.ExecutedAt.After(win.End) {
			continue
		}
		if !update.ExecutedAt.After(win.Start) {
			if !update.ActivityAt.After(win.End) {
				in.Earlier = append(in.Earlier, update.Row)
			}
			continue
		}
		row := update.Row
		if update.ActivityAt.After(win.End) {
			// A new decision landed between window close and this read.
			// Count the execution now. Describe the decision next time.
			row.Verdict, row.RollbackState, row.SavedHours = outcomes.VerdictPending, "", nil
		}
		in.Outcomes.Rows = append(in.Outcomes.Rows, row)
	}
	in.Outcomes.Summary = outcomes.Summarize(in.Outcomes.Rows)
}

// A busy database can displace a failed recovery from recent history.
// The same snapshot carries a separate bounded page of unresolved harm.
// Include only updates in this window and count each action once.
func digestActivityRows(feed outcomes.ActivityResult, win Window) []outcomes.ActivityRow {
	rows := feed.Rows
	if !feed.Truncated || len(feed.Outstanding) == 0 {
		return rows
	}
	seen := make(map[int64]bool, len(rows))
	for _, r := range rows {
		seen[r.ActionID] = true
	}
	for _, r := range feed.Outstanding {
		if seen[r.ActionID] || !r.ActivityAt.After(win.Start) || r.ActivityAt.After(win.End) {
			continue
		}
		seen[r.ActionID] = true
		rows = append(rows, r)
	}
	return rows
}

func (w *Worker) readHeldBack(ctx context.Context) ([]ledger.WithheldEntry, bool, error) {
	rctx, cancel := context.WithTimeout(ctx, digestSourceTimeout)
	defer cancel()
	entries, truncated, err := ledger.ListOpenWithheld(rctx, w.pool,
		ledger.WithheldFilter{Limit: ledger.MaxWithheldLimit})
	if err != nil {
		w.logFn("WARN", "briefing: [%s] digest: read held-back decisions: %v",
			w.database, err)
	}
	return entries, truncated, err
}

func (w *Worker) readInbox(ctx context.Context) (*InboxCounts, error) {
	if w.inbox == nil {
		return nil, errors.New("no inbox counter is wired")
	}
	rctx, cancel := context.WithTimeout(ctx, digestSourceTimeout)
	defer cancel()
	counts, err := w.inbox(rctx, w.database)
	if err != nil {
		w.logFn("WARN", "briefing: [%s] digest: count the inbox: %v", w.database, err)
		return nil, err
	}
	return &counts, nil
}
