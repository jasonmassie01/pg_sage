package analyzer

import (
	"fmt"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/sanitize"
)

// ioWaitRatio computes the fraction of total query execution time spent
// on block I/O (reads + writes) across all tracked queries. Returns 0
// when there is no meaningful execution time. The blk_read_time and
// blk_write_time columns in pg_stat_database require track_io_timing=on;
// when disabled they stay at 0, so this naturally returns 0.
func ioWaitRatio(snap *collector.Snapshot) float64 {
	var totalExec, totalIO float64
	for _, q := range snap.Queries {
		totalExec += q.TotalExecTime
		totalIO += q.BlkReadTime + q.BlkWriteTime
	}
	if totalExec <= 0 {
		return 0
	}
	ratio := totalIO / totalExec
	if ratio > 1 {
		ratio = 1
	}
	return ratio
}

// ioSaturated returns true when the system is I/O-bound: combined
// block read + write time exceeds 50% of total query execution time.
func ioSaturated(snap *collector.Snapshot) bool {
	return ioWaitRatio(snap) > 0.50
}

// ruleTableBloat flags tables where the dead tuple ratio exceeds the
// configured threshold. When the system is I/O-saturated, findings
// are downgraded from "warning" to "info" and carry no SQL (detail
// deferred_reason = io_saturated): the VACUUM is deferred, so neither the
// recommendation store nor the executor can act on it (vacuum-06).
func ruleTableBloat(
	current *collector.Snapshot,
	_ *collector.Snapshot,
	cfg *config.Config,
	_ *RuleExtras,
) []Finding {
	threshold := float64(cfg.Analyzer.TableBloatDeadTuplePct) / 100.0
	var findings []Finding

	minRows := int64(cfg.Analyzer.TableBloatMinRows)
	saturated := ioSaturated(current)
	logging := maintenanceLogging(current, false)

	for _, t := range current.Tables {
		total := t.DeadShareBase()
		if total < minRows {
			continue
		}
		if total == 0 {
			total = 1
		}
		deadRatio := float64(t.NDeadTup) / float64(total)
		if deadRatio <= threshold {
			continue
		}

		finding := tableBloatFinding(current, t, deadRatio, saturated)
		finding.Recommendation += logging.guidance(t)
		if saturated {
			finding.Detail["deferred_reason"] = "io_saturated"
		} else {
			finding.RecommendedSQL = fmt.Sprintf("VACUUM %s;",
				sanitize.QuoteQualifiedName(t.SchemaName, t.RelName))
			finding.ActionRisk = "safe"
		}
		findings = append(findings, finding)
	}
	return findings
}

// ruleXIDWraparound flags databases approaching XID wraparound.
// xidAge is obtained from: SELECT age(datfrozenxid) FROM pg_database
// WHERE datname = current_database().
func ruleXIDWraparound(xidAge int64, cfg *config.Config) []Finding {
	var findings []Finding

	if xidAge < cfg.Analyzer.XIDWraparoundWarning {
		return findings
	}

	severity := "warning"
	if xidAge >= cfg.Analyzer.XIDWraparoundCritical {
		severity = "critical"
	}

	findings = append(findings, Finding{
		Category:         "xid_wraparound",
		Severity:         severity,
		ObjectType:       "database",
		ObjectIdentifier: "current_database",
		Title: fmt.Sprintf(
			"XID age is %d (wraparound risk)",
			xidAge,
		),
		Detail: map[string]any{
			"xid_age":            xidAge,
			"warning_threshold":  cfg.Analyzer.XIDWraparoundWarning,
			"critical_threshold": cfg.Analyzer.XIDWraparoundCritical,
			// Read-only diagnostic, kept out of RecommendedSQL: it is not an
			// action, and its pg_stat_activity read made the self-monitor
			// filter classify the finding as pg_sage's own and drop it (G2-B03).
			"diagnostic_sql": xidDiagnosticSQL,
		},
		Recommendation: "Identify what holds the xmin horizon: " +
			"long-running transactions (pg_stat_activity backend_xmin), " +
			"replication slots (catalog_xmin), or orphaned prepared " +
			"transactions (pg_prepared_xacts). Autovacuum is already " +
			"trying to freeze -- unblock it by resolving the holder.",
		ActionRisk: "moderate",
	})
	return findings
}

// xidDiagnosticSQL lists the sessions holding back the xmin horizon.
const xidDiagnosticSQL = "SELECT pid, usename, state, " +
	"age(backend_xmin) AS xmin_age, " +
	"left(query,80) AS query " +
	"FROM pg_stat_activity " +
	"WHERE backend_xmin IS NOT NULL " +
	"ORDER BY age(backend_xmin) DESC LIMIT 5;"

func tableBloatFinding(
	current *collector.Snapshot, t collector.TableStats, deadRatio float64, saturated bool,
) Finding {
	severity := "warning"
	recommendation := "Run VACUUM to reclaim dead tuple space."
	if saturated {
		severity = "info"
		recommendation = "Table needs vacuum but system is " +
			"I/O-saturated; deferring until I/O pressure drops."
	}

	ident := t.SchemaName + "." + t.RelName
	detail := map[string]any{
		"n_live_tup":     t.NLiveTup,
		"n_dead_tup":     t.NDeadTup,
		"dead_ratio":     deadRatio,
		"last_vacuum":    t.LastVacuum,
		"io_saturated":   saturated,
		"io_wait_ratio":  ioWaitRatio(current),
		"relpersistence": t.Relpersistence,
	}
	if t.IsUnlogged() {
		detail["unlogged"] = true
		recommendation += " Note: this is an UNLOGGED table " +
			"(no WAL, not crash-safe)."
	}
	finding := Finding{
		Category:         "table_bloat",
		Severity:         severity,
		ObjectType:       "table",
		ObjectIdentifier: ident,
		Title: fmt.Sprintf(
			"Table %s has %.1f%% dead tuples",
			ident, deadRatio*100,
		),
		Detail:         detail,
		Recommendation: recommendation,
	}
	return finding
}
