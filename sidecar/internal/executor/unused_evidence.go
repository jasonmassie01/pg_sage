package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
)

// defaultUnusedWindow is analyzer.unused_index_window_days when unset.
const defaultUnusedWindow = 7 * 24 * time.Hour

// unusedEvidence is the live state an unused-index drop rests on.
type unusedEvidence struct {
	matches int       // indexes with that schema-qualified name
	scans   int64     // their idx_scan
	epoch   time.Time // the database's relation stats epoch; zero if unknown
	// lastScan is last_idx_scan (PG16+); nil before PG16 or never scanned.
	lastScan *time.Time
}

// Read the live count, last scan and individual reset in one pass. Older
// servers lack the newer columns. A missing database row leaves the epoch
// unknown regardless of how old a surviving scan appears.
const unusedEvidenceSQL = `/* pg_sage executor */ SELECT
  x.matches, x.scans,
  (SELECT GREATEST(d.stats_reset, pg_postmaster_start_time(), x.reset_at)
     FROM pg_catalog.pg_stat_database d WHERE d.datname = current_database()),
  x.last_scan
FROM (
  SELECT count(*) AS matches, COALESCE(max(s.idx_scan), 0) AS scans,
         max((to_jsonb(s) ->> 'stats_reset')::timestamptz) AS reset_at,
         max((to_jsonb(s) ->> 'last_idx_scan')::timestamptz) AS last_scan
  FROM pg_catalog.pg_stat_all_indexes s
  WHERE s.schemaname || '.' || s.indexrelname = $1
) x`

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// readUnusedEvidence reads the live evidence for ident ("schema.index").
func readUnusedEvidence(ctx context.Context, q rowQuerier, ident string) (
	unusedEvidence, error) {
	var ev unusedEvidence
	var epoch *time.Time
	if err := q.QueryRow(ctx, unusedEvidenceSQL, ident).
		Scan(&ev.matches, &ev.scans, &epoch, &ev.lastScan); err != nil {
		return unusedEvidence{}, fmt.Errorf("read unused-index evidence for %s: %w", ident, err)
	}
	if epoch != nil {
		ev.epoch = *epoch
	}
	return ev, nil
}

// broken returns why the evidence does not support a drop at now, or "".
// It holds when the index exists exactly once and either has zero scans
// while the statistics have run, without a reset, for at least the window,
// or (PG16+) was last scanned at least one window ago (G-P0-12).
func (u unusedEvidence) broken(now time.Time, window time.Duration) string {
	switch {
	case u.matches == 0:
		return "index not found"
	case u.matches > 1:
		return "index name is ambiguous"
	case u.scans > 0 && (u.lastScan == nil || now.Sub(*u.lastScan) < window):
		return fmt.Sprintf("index was scanned (%d scans)", u.scans)
	case u.epoch.IsZero():
		return "statistics epoch unknown"
	case now.Sub(u.epoch) < window:
		return fmt.Sprintf("statistics reset at %s, inside the %d-day unused window "+
			"(observation must restart at the reset)",
			u.epoch.UTC().Format(time.RFC3339), int(window/(24*time.Hour)))
	}
	return ""
}

// unusedWindow is the configured unused-index window.
func unusedWindow(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Analyzer.UnusedIndexWindowDays <= 0 {
		return defaultUnusedWindow
	}
	return time.Duration(cfg.Analyzer.UnusedIndexWindowDays) * 24 * time.Hour
}

// ErrUnusedEvidenceBroken refuses an unused-index drop whose evidence no
// longer holds live: the index was scanned, the statistics were reset
// inside the unused window, or the index is gone (HTTP 409).
var ErrUnusedEvidenceBroken = errors.New("unused-index evidence no longer holds")

// unusedEvidenceError names the index and the failed check for the
// operator.
func unusedEvidenceError(ident, reason string) error {
	return fmt.Errorf("%w for %s: %s; not dropping it", ErrUnusedEvidenceBroken, ident, reason)
}

// unusedEvidenceReason re-checks the evidence for an unused_index drop of
// ident live and returns why it does not hold, or "". A failed read does
// not hold (fail closed).
func (e *Executor) unusedEvidenceReason(ctx context.Context, ident string) string {
	if e.pool == nil {
		return "no database to check it against"
	}
	return e.checkUnusedOn(ctx, e.pool, ident)
}

func (e *Executor) checkUnusedOn(ctx context.Context, q rowQuerier, ident string) string {
	ev, err := readUnusedEvidence(ctx, q, ident)
	if err != nil {
		return "it could not be checked: " + err.Error()
	}
	now := time.Now
	if e.unusedNow != nil {
		now = e.unusedNow
	}
	return ev.broken(now(), unusedWindow(e.cfg))
}

// unusedDropRefused re-checks an unused-index finding's evidence live and
// reports whether the drop must not proceed: the analyzer resolves a
// finding whose window contains a reset on its next cycle, but this cycle
// may come first.
func (e *Executor) unusedDropRefused(ctx context.Context, f analyzer.Finding) bool {
	if f.Category != "unused_index" {
		return false
	}
	reason := e.unusedEvidenceReason(ctx, f.ObjectIdentifier)
	if reason == "" {
		return false
	}
	e.logFn("executor", "not dropping %s: unused-index evidence does not hold: %s",
		f.ObjectIdentifier, reason)
	return true
}

// checkManualUnusedEvidence refuses an operator-approved unused-index drop
// whose evidence no longer holds: the approval was given on the finding's
// evidence, and a scan or a reset since then invalidates it.
func (e *Executor) checkManualUnusedEvidence(ctx context.Context, f manualFinding) error {
	if f.category != "unused_index" {
		return nil
	}
	if reason := e.unusedEvidenceReason(ctx, f.ident); reason != "" {
		return unusedEvidenceError(f.ident, reason)
	}
	return nil
}
