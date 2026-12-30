package rca

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

// Lock-chain fast path (Sage SRE M0). The analyzer cycle (default 600 s)
// is too slow to page on a blocking chain, so a separate ticker probes
// lock chains every rca.lock_chain_interval_seconds (default 15 s) and
// opens or updates the lock_contention incident at once. Escalation and
// auto-resolution still count analyzer cycles, so their configured
// meaning is unchanged; a fast-path sighting only defers auto-resolution
// until the next analyzer cycle has seen the chain gone.

// fastPathTickTimeout bounds one fast-path tick (probe + persistence).
const fastPathTickTimeout = 30 * time.Second

// ObserveLockChains records a fast-path lock-chain observation. It opens
// the lock_contention incident or refreshes the open one (last seen,
// severity, backend identities) without counting an analyzer cycle, and
// returns the incident it touched. Nil or quiet findings are a no-op.
func (e *Engine) ObserveLockChains(
	ctx context.Context, findings []analyzer.Finding,
) []Incident {
	if e == nil {
		return nil
	}
	e.syncResolved(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	sig := e.detectLockContention(findings)
	if sig == nil {
		return nil
	}
	var out []Incident
	for _, inc := range lockGroups(sig) {
		out = e.recordLockIncident(out, inc)
	}
	return out
}

// Caller holds e.mu. Early notices and full findings share one incident per table.
func (e *Engine) recordLockIncident(seen []Incident, inc Incident) []Incident {
	inc.DatabaseName = e.databaseName
	e.observe(&inc)
	e.markFired(inc.SignalIDs[0])
	if open, ok := e.openByIdentity(identityString(&inc)); ok {
		return append(seen, open)
	}
	return seen
}

// LockChainProbe returns the current lock_chain findings for one
// database (analyzer.ProbeLockChains in production).
type LockChainProbe func(ctx context.Context) ([]analyzer.Finding, error)

// LockChainTicker runs the fast path for one monitored database.
type LockChainTicker struct {
	eng      *Engine
	pool     *pgxpool.Pool
	probe    LockChainProbe
	waits    *analyzer.LockChainObserver
	safeApps []string
	interval time.Duration
	logFn    func(string, string, ...any)

	// nudges brings the next observation forward (migration-05): at most
	// one is queued, and one is accepted per nudgeInterval.
	nudges    chan struct{}
	nudgeMu   sync.Mutex
	lastNudge time.Time

	// Seams for tests; production uses time.Ticker and the methods below.
	now       func() time.Time
	newTicker func(time.Duration) (<-chan time.Time, func())
	tick      func(context.Context) error
	hydrate   func(context.Context) error
}

// NewLockChainTicker binds the fast path to an engine, the database's
// pool (its incident store) and a probe. interval <= 0 disables Run.
func NewLockChainTicker(
	eng *Engine, pool *pgxpool.Pool, probe LockChainProbe,
	interval time.Duration, logFn func(string, string, ...any),
) *LockChainTicker {
	t := &LockChainTicker{eng: eng, pool: pool, probe: probe,
		interval: interval, logFn: logFn, newTicker: realTicker,
		nudges: make(chan struct{}, 1), now: time.Now}
	t.tick = t.Tick
	t.hydrate = func(ctx context.Context) error {
		return eng.Hydrate(ctx, pool)
	}
	return t
}

func realTicker(d time.Duration) (<-chan time.Time, func()) {
	tk := time.NewTicker(d)
	return tk.C, tk.Stop
}

// Interval is the configured fast-path period (0 = disabled).
func (t *LockChainTicker) Interval() time.Duration { return t.interval }

// Run ticks until ctx is done. A failed tick is logged and the loop
// continues; it never blocks the analyzer.
func (t *LockChainTicker) Run(ctx context.Context) {
	if t.interval <= 0 {
		return
	}
	ticks, stop := t.newTicker(t.interval)
	defer stop()
	last := t.now()
	var broughtForward time.Time
	for {
		due := t.extraCheck(last)
		var follow <-chan time.Time
		if !due.IsZero() {
			follow = time.After(due.Sub(t.now()))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.waits.AlertChanged():
			continue
		case <-ticks:
			if !broughtForward.IsZero() && t.now().Sub(broughtForward) < 5*time.Second {
				continue
			}
		case <-follow:
			// A simultaneous observation may have removed the last waiter.
			if at := t.extraCheck(last); at.IsZero() || at.After(t.now()) {
				continue
			}
			broughtForward = t.now()
		case <-t.nudges:
			broughtForward = t.now()
		}
		last = t.now()
		t.runTick(ctx)
	}
}

// WatchWaits attaches the observer and copies the safe application patterns.
// A notice can describe a pile-up early. A finding still requires a minute of waiting.
func (t *LockChainTicker) WatchWaits(o *analyzer.LockChainObserver, ignoredApps ...string) {
	t.waits = o
	t.safeApps = pileupExclusions(ignoredApps)
}

func (t *LockChainTicker) extraCheck(last time.Time) time.Time {
	due := t.waits.AlertDeadline()
	if !due.After(last) {
		// A failed probe leaves its old evidence intact. Do not spin on it.
		due = time.Time{}
	}
	if t.interval > 5*time.Second && t.eng != nil && t.eng.lockOpen() {
		if fast := last.Add(5 * time.Second); due.IsZero() || fast.Before(due) {
			return fast
		}
	}
	return due
}

func (t *LockChainTicker) runTick(ctx context.Context) {
	if err := t.tick(ctx); err != nil {
		t.logFn("WARN", "rca: lock-chain fast path: %v", err)
	}
}

// nudgeInterval rate-limits Nudge.
const nudgeInterval = 10 * time.Second

// Nudge asks Run for an observation now instead of at the next interval:
// the migration detector calls it while a tracked DDL waits on a lock. It
// is accepted at most once per 10 s, never blocks, and reports whether a
// tick was queued. A nil or disabled ticker ignores it.
func (t *LockChainTicker) Nudge() bool {
	if t == nil || t.interval <= 0 {
		return false
	}
	t.nudgeMu.Lock()
	defer t.nudgeMu.Unlock()
	now := t.now()
	if !t.lastNudge.IsZero() && now.Sub(t.lastNudge) < nudgeInterval {
		return false
	}
	select {
	case t.nudges <- struct{}{}:
		t.lastNudge = now
		return true
	default:
		return false
	}
}

// Tick runs one fast-path pass: load incident state, probe lock chains,
// record the observation and persist (which also notifies). Nothing is
// written when no chain is found and no delivery is pending.
func (t *LockChainTicker) Tick(run context.Context) error {
	ctx, cancel := context.WithTimeout(run, fastPathTickTimeout)
	defer cancel()
	if err := t.hydrate(ctx); err != nil {
		return fmt.Errorf("hydrate incident state: %w", err)
	}
	if t.probe == nil {
		return errors.New("lock-chain probe not configured")
	}
	before, _ := t.waits.Sample()
	findings, err := t.probe(ctx)
	if err != nil {
		if t.eng.observeLockSilence(nil, false) {
			err = errors.Join(err, t.eng.persistIncidents(ctx, run, t.pool))
		}
		return fmt.Errorf("lock-chain probe: %w", err)
	}
	seen := t.eng.ObserveLockChains(ctx, findings)
	seen = t.withPileups(ctx, before, seen)
	dirty := t.eng.observeLockSilence(seen, true)
	if !dirty && len(seen) == 0 && !t.eng.HasPending() {
		return nil
	}
	if err := t.eng.persistIncidents(ctx, run, t.pool); err != nil {
		return fmt.Errorf("persist incidents: %w", err)
	}
	return nil
}
