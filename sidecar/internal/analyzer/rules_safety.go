package analyzer

import (
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

func safetyKnown(s, _ *collector.Snapshot) bool {
	return s.System.Safety != nil && s.Available("tables")
}

func ruleSafety(s, _ *collector.Snapshot, _ *config.Config, extra *RuleExtras) []Finding {
	var out []Finding
	x := s.System.Safety
	if x == nil {
		return nil
	}
	server := func(cat, sev, title, fix string) {
		out = append(out, Finding{Category: cat, Severity: sev, ObjectType: "database",
			ObjectIdentifier: cat, Title: title, Recommendation: fix})
	}
	if !archiverDeferred(extra) {
		if !x.Fsync {
			server("unsafe_writes", "critical", "A crash could destroy saved data",
				"Restore fsync and verify the storage is durable before accepting writes.")
		}
		if !x.FullPageWrites {
			server("torn_pages", "warning", "Postgres is skipping full page writes",
				"Restore full_page_writes to protect pages after a power failure.")
		}
	}
	if x.ChecksumFailures != nil && *x.ChecksumFailures > 0 {
		server("damaged_data", "critical", "Postgres recorded a checksum failure",
			"Inspect the server log and verify a separate restore before repairing data.")
		out[len(out)-1].Detail = map[string]any{"checksum_failures": *x.ChecksumFailures}
	}
	if !x.Cleanup {
		if !archiverDeferred(extra) {
			server("cleanup_switched_off", "warning", "Automatic cleanup is off on this server",
				"Check why autovacuum is off and arrange cleanup before it falls behind.")
		}
		return out
	}
	for _, t := range s.Tables {
		rows, known := t.Rows()
		opts, ok := parseAutovacuumOptions(t.Reloptions)
		if !known || rows < 10000 || !ok || !opts.disabled || t.Relkind == "p" {
			continue
		}
		name := t.SchemaName + "." + t.RelName
		out = append(out, Finding{Category: "cleanup_switched_off", Severity: "warning",
			ObjectType: "table", ObjectIdentifier: name,
			Title:          "Automatic cleanup is off for " + name,
			Recommendation: "Check the maintenance schedule before enabling autovacuum."})
	}
	return out
}

// An unsuccessful read can neither confirm an issue nor prove that one cleared.
// A partly visible set may still report observed hits, but must not clear the rest.
func (a *Analyzer) holdMissingEvidence(rule RuleSpec, s *collector.Snapshot) bool {
	switch rule.Name {
	case "wal_archive_failing", "wal_archive_stale":
		if s.Available("archiver") && s.Archiver != nil && s.Archiver.ArchiveMode == "off" {
			a.eval.missing("not_applicable", rule.Categories...)
			return true
		}
	case "replication_lag":
		if s.Copies != nil {
			a.holdCopyLag(s.Copies)
		} else {
			a.eval.fail("copy_gone")
		}
		if s.CopyHistoryFailed {
			a.eval.fail("replication_lag")
		}
	case "unused_indexes", "missing_fk_indexes":
		if !s.Available("indexes") || !s.Available("foreign_keys") ||
			!s.Available("tables") || !partitionsKnown(s) {
			a.eval.fail(rule.Categories...)
			return true
		}
	case "stale_statistics":
		for _, t := range s.Tables {
			if t.StatsState == "unknown" || t.StatsState == "no_right" {
				a.eval.keep("stale_statistics", t.SchemaName+"."+t.RelName)
			}
		}
	case "table_bloat", "autovacuum_tuning":
		if rule.Name == "autovacuum_tuning" && s.System.Safety == nil && !s.CollectedAt.IsZero() {
			a.eval.fail(rule.Categories...)
			return true
		}
		at := s.System.RelationStatsEpoch
		if !at.IsZero() && s.CollectedAt.Sub(at) < 24*time.Hour {
			a.eval.missing("learning", rule.Categories...)
			return true
		}
	case "slow_queries":
		if !s.StatsEpoch.IsZero() && s.CollectedAt.Sub(s.StatsEpoch) < 10*time.Minute {
			a.eval.missing("learning", rule.Categories...)
			return true
		}
	}
	return false
}
