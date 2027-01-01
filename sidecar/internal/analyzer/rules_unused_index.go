package analyzer

import (
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

// ruleUnusedIndexes flags indexes that are not primary keys, not unique,
// and have gone unused for a full window of clean evidence: zero scans
// since a clock that restarts at every statistics reset (G2-B07, snapshot
// dedupe follow-up), or (PG16+) a last_idx_scan older than the window,
// which is durable evidence of its own (G-P0-12). The evidence drives an
// autonomous DROP INDEX, which is never automatic while standby index
// usage is unknown (G-P0-12). An index attached to a partitioned index is
// never flagged (PostgreSQL refuses to drop it alone); its partitioned
// parent is rolled up instead (rules-03).
func ruleUnusedIndexes(
	current *collector.Snapshot,
	previous *collector.Snapshot,
	cfg *config.Config,
	extras *RuleExtras,
) []Finding {
	ev := newUnusedEval(current, previous, cfg, extras)
	rollup := newPartitionRollup(current)
	var findings []Finding
	var reserved map[int64]bool
	for _, idx := range current.Indexes {
		since, unused := ev.evaluate(idx)
		// Only actionable indexes and rollups can intersect a reserved OID.
		// Avoid a second duplicate scan while evidence is still accumulating.
		if reserved == nil && unused && (idx.IndexRelID != 0 || idx.ParentIndexOID != 0) {
			reserved = duplicateReservations(current)
		}
		rollup.note(idx, unused && !reserved[int64(idx.IndexRelID)], since)
		if !unused || idx.ParentIndexOID != 0 || reserved[int64(idx.IndexRelID)] {
			continue
		}
		ident := idx.SchemaName + "." + idx.IndexRelName
		days := int(ev.now.Sub(since) / (24 * time.Hour))
		f := unusedIndexFinding(idx, ident, ev.unlogged, days)
		f.Detail["observed_days"] = days
		f.Detail["unused_since"] = since.UTC().Format(time.RFC3339)
		if epoch := indexEpoch(idx, ev.epoch); !epoch.IsZero() {
			f.Detail["stats_epoch"] = epoch.UTC().Format(time.RFC3339)
		}
		findings = append(findings, WithStandbyGate(f, ev.standbyRisk))
	}
	findings = append(findings, rollup.findings(ev.now, ev.standbyRisk, reserved)...)
	return unambiguousDrops(current, findings)
}

// Protect both sides of a proposed replacement for this snapshot only.
func duplicateReservations(current *collector.Snapshot) map[int64]bool {
	reserved := make(map[int64]bool)
	for _, f := range ruleDuplicateIndexes(current, nil, nil, nil) {
		for _, key := range []string{"drop_index_oid", "keep_index_oid"} {
			if oid, ok := f.Detail[key].(int64); ok && oid != 0 {
				reserved[oid] = true
			}
		}
	}
	return reserved
}

// unusedEval holds what one unused-index pass reads for every index.
type unusedEval struct {
	extras         *RuleExtras
	window         time.Duration
	now, epoch     time.Time
	prev           map[string]collector.IndexStats
	unlogged       map[string]bool
	fkRequirements map[tableKey][][]string
	byTable        map[tableKey][]collector.IndexStats
	standbyRisk    StandbyRisk
}

func newUnusedEval(
	current, previous *collector.Snapshot, cfg *config.Config, extras *RuleExtras,
) *unusedEval {
	ev := &unusedEval{
		extras:      extras,
		window:      time.Duration(cfg.Analyzer.UnusedIndexWindowDays) * 24 * time.Hour,
		now:         extras.now(),
		epoch:       relationStatsEpoch(current, extras),
		prev:        previousIndexes(previous),
		unlogged:    buildUnloggedSet(current),
		standbyRisk: StandbyUsageUnknown(current),
	}
	if len(current.ForeignKeys) > 0 {
		ev.fkRequirements = buildFKRequirements(current)
		ev.byTable = indexesByTable(current.Indexes)
	}
	return ev
}

// Database-wide evidence can be sampled before a single-index reset.
func indexEpoch(idx collector.IndexStats, epoch time.Time) time.Time {
	if idx.StatsReset != nil && idx.StatsReset.After(epoch) {
		return *idx.StatsReset
	}
	return epoch
}

// evaluate reports whether idx has been unused for the whole window, and
// since when, keeping its unused clock.
func (ev *unusedEval) evaluate(idx collector.IndexStats) (time.Time, bool) {
	ident := idx.SchemaName + "." + idx.IndexRelName
	if missingDropIdentity(idx) || scannedWithin(idx, ev.window, ev.now) {
		// Used recently: restart the observation window so a later
		// pg_stat_reset/crash does not look like weeks of disuse.
		ev.extras.forgetUnused(ident)
		return time.Time{}, false
	}
	if isSystemSchema(idx.SchemaName) ||
		idx.IsPrimary || idx.IsUnique || !idx.IsValid {
		return time.Time{}, false
	}
	// Skip indexes recently created by the executor.
	if _, ok := ev.extras.RecentlyCreated[idx.IndexRelName]; ok {
		return time.Time{}, false
	}
	if indexIsOnlyFKSupport(idx, ev.byTable, ev.fkRequirements) {
		return time.Time{}, false
	}
	since := unusedClock(ev.extras, idx, ident, ev.prev[ident], indexEpoch(idx, ev.epoch), ev.now)
	// For an attached leaf a drop affects the whole parent. Apply the
	// size floor once, to the sum of the children.
	tiny := idx.ParentIndexOID == 0 && idx.IndexBytes < 10<<20
	if idx.Facts != nil && (idx.Facts.Pinned() || tiny ||
		idx.IndexDef == "" || indexSupportsFKRequirement(idx, ev.fkRequirements)) {
		return since, false
	}
	return since, ev.now.Sub(since) >= ev.window
}

// scannedWithin reports whether the index counts as used within window:
// without last_idx_scan (before PG16) any scan since the stats epoch does.
func scannedWithin(idx collector.IndexStats, window time.Duration, now time.Time) bool {
	if idx.IdxScan == 0 {
		return false
	}
	return idx.LastIdxScan == nil || now.Sub(*idx.LastIdxScan) < window
}

// unusedClock is when the index's unused window starts. An index that was
// scanned, but last longer ago than the window, is unused since that scan:
// the last scan and all available reset times bound the window. An unrelated
// reset or restart can be newer than the surviving scan. Zero-scan indexes
// also require a continuous observation history.
func unusedClock(
	extras *RuleExtras, idx collector.IndexStats, ident string,
	prev collector.IndexStats, epoch, now time.Time,
) time.Time {
	if idx.IdxScan > 0 && idx.LastIdxScan != nil {
		extras.forgetUnused(ident)
		if epoch.After(*idx.LastIdxScan) {
			return epoch
		}
		return *idx.LastIdxScan
	}
	return unusedSince(extras, idx, ident, prev, epoch, now)
}

// relationStatsEpoch is the later of the epoch the snapshot recorded and
// the one the analyzer read live: either alone proves a reset.
func relationStatsEpoch(current *collector.Snapshot, extras *RuleExtras) time.Time {
	epoch := extras.StatsEpoch
	if current.System.RelationStatsEpoch.After(epoch) {
		epoch = current.System.RelationStatsEpoch
	}
	return epoch
}

// previousIndexes indexes the previous snapshot's indexes by identity.
func previousIndexes(previous *collector.Snapshot) map[string]collector.IndexStats {
	out := map[string]collector.IndexStats{}
	if previous == nil {
		return out
	}
	for _, idx := range previous.Indexes {
		out[idx.SchemaName+"."+idx.IndexRelName] = idx
	}
	return out
}

// unusedSince returns the start of the index's clean zero-scan window and
// records the first-seen part of it. The clock starts at the first
// zero-scan sample of this object; it restarts now for a new object under
// the name (another oid) and for a counter that went down since the
// previous sample; and the window never starts before the relation stats
// epoch, the last reset.
func unusedSince(
	extras *RuleExtras, idx collector.IndexStats, ident string,
	prev collector.IndexStats, epoch, now time.Time,
) time.Time {
	if extras.IndexOID == nil {
		extras.IndexOID = map[string]uint32{}
	}
	since, seen := extras.FirstSeen[ident]
	known := extras.IndexOID[ident]
	newObject := idx.IndexRelID != 0 && known != 0 && known != idx.IndexRelID
	sameObject := prev.IndexRelID == idx.IndexRelID
	decreased := sameObject && prev.IndexRelName != "" && prev.IdxScan > idx.IdxScan
	if !seen || newObject || decreased {
		since = now
	}
	// A missing future object timestamp must not revive pre-reset evidence.
	// Only the object stamp is durable here. The live database bound can
	// include the current time as a fail-closed fallback on a failed read.
	since = indexEpoch(idx, since)
	extras.FirstSeen[ident] = since
	if extras.zeroScanSeen != nil {
		extras.zeroScanSeen[ident] = true
	}
	if idx.IndexRelID != 0 {
		extras.IndexOID[ident] = idx.IndexRelID
	}
	if epoch.After(since) {
		return epoch
	}
	return since
}

// forgetUnused drops an index's unused clock: it was used.
func (e *RuleExtras) forgetUnused(ident string) {
	delete(e.FirstSeen, ident)
	delete(e.IndexOID, ident)
}

// now returns the rule clock (tests set Now).
func (e *RuleExtras) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func unusedIndexFinding(
	idx collector.IndexStats, ident string,
	unlogged map[string]bool, windowDays int,
) Finding {
	severity := "warning"
	rec := "Drop unused index to save disk and write overhead."
	title := fmt.Sprintf("Unused index %s (0 scans for %d+ days)", ident, windowDays)
	detail := map[string]any{
		"table":          idx.RelName,
		"index_def":      idx.IndexDef,
		"size":           idx.IndexBytes,
		"usage_evidence": "zero_scans",
	}
	if idx.IdxScan > 0 && idx.LastIdxScan != nil {
		detail["usage_evidence"] = "last_idx_scan"
		detail["last_idx_scan"] = idx.LastIdxScan.UTC().Format(time.RFC3339)
		detail["idx_scan"] = idx.IdxScan
		title = fmt.Sprintf("Unused index %s (not scanned for %d+ days)", ident, windowDays)
	}
	if unlogged[idx.SchemaName+"."+idx.RelName] {
		severity = "info"
		detail["unlogged"] = true
		rec += " (unlogged table — indexes lost on crash)"
	}
	f := Finding{
		Category:         "unused_index",
		Severity:         severity,
		ObjectType:       "index",
		ObjectIdentifier: ident,
		Title:            title,
		Detail:           detail,
		Recommendation:   rec,
		RecommendedSQL:   dropIndexSQL(idx),
		RollbackSQL:      idx.IndexDef + ";",
		ActionRisk:       "safe",
	}
	return withIndexIdentity(f, idx.IndexRelID, idx.TableOID, idx.DatabaseOID)
}
