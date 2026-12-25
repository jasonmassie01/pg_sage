package analyzer

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/extschema"
)

// checkWorkMemPromotion evaluates the 24-hour role workload in production.
// Readers without host telemetry bindings can only describe a role-level work_mem promotion
// advisory finding per v0.8.5 plan §5 (Feature 3).
//
// Signal: for each role whose active query_hints contain a
// `Set(work_mem "NMB")` directive attached to five or more
// queries, report their peak as evidence for a person. Per-query
// values cannot establish a safe role default. The threshold is
// cfg.Analyzer.WorkMemPromotionThreshold (default 5).
//
// Design choices from plan §5.2:
//   - Joins sage.query_hints to pg_stat_statements on queryid, and
//     pg_roles on s.userid. Using pg_roles (not pg_user) so NOLOGIN
//     roles inheriting from group roles are reachable (CHECK-W08).
//   - Groups on role only, selects max(hint_mb) as evidence,
//     since downgrading would re-trigger the per-query hints
//     (CHECK-W04 tiebreak by max).
//   - Regex ~ with capture form survives hint_text containing other
//     Set directives around the work_mem one.
//   - Role name passed through QuoteIdentifier so reserved words
//     and mixed-case names quote correctly (CHECK-W07, W09).
//
// This is advisory-only: the executor never applies ALTER ROLE
// autonomously in v0.8.5 because role-level changes have a broader
// blast radius than the tuner's per-query surface.
func (a *Analyzer) checkWorkMemPromotion(ctx context.Context) []Finding {
	if a.pool == nil {
		return nil
	}
	threshold := a.currentConfig().Analyzer.WorkMemPromotionThreshold
	if threshold <= 0 {
		return nil
	}
	if a.roleMemory != nil {
		return a.measuredRoleSpills(ctx)
	}
	db := a.catalog()
	rel, err := extschema.StatementsRel(ctx, db, "pg_stat_statements")
	var rows pgx.Rows
	if err == nil {
		rows, err = db.Query(ctx, workMemPromotionSQL(rel), threshold)
	}
	if err != nil {
		a.evalFail("work_mem_promotion")
		a.logFn("WARN", "analyzer: work_mem promotion query: %v", err)
		return nil
	}
	defer rows.Close()

	var findings []Finding
	for rows.Next() {
		var role string
		var hintCount, maxMB int
		if err := rows.Scan(&role, &hintCount, &maxMB); err != nil {
			a.logFn("WARN", "analyzer: work_mem promotion scan: %v", err)
			continue
		}
		findings = append(findings,
			buildWorkMemPromotionFinding(role, hintCount, maxMB, threshold))
	}
	if err := rows.Err(); err != nil {
		a.evalFail("work_mem_promotion")
		a.logFn("WARN", "analyzer: work_mem promotion rows: %v", err)
	}
	return findings
}

// buildWorkMemPromotionFinding assembles the advisory finding for
// one (role, max_mb, hint_count) tuple. Pure function, no I/O, so
// it can be unit-tested without a database.
func buildWorkMemPromotionFinding(
	role string, hintCount, maxMB, threshold int,
) Finding {
	quoted := quoteRoleIdentifier(role)
	title := fmt.Sprintf("Review memory use for %s across %d queries", quoted, hintCount)
	rec := fmt.Sprintf("%d queries for %s have work_mem hints up to %dMB. "+
		"Review spills and concurrent sorts or hashes under peak load. "+
		"Record the previous setting for this role and database. "+
		"Test one session first and compare memory use before changing a default.",
		hintCount, quoted, maxMB)
	return Finding{
		Category:         "work_mem_promotion",
		Severity:         "info",
		ObjectType:       "role",
		ObjectIdentifier: role,
		Title:            title,
		Detail: map[string]any{
			"role_name":          role,
			"hint_count":         hintCount,
			"threshold":          threshold,
			"suggested_work_mem": fmt.Sprintf("%dMB", maxMB),
			"max_mb":             maxMB,
		},
		Recommendation: rec,
		ActionRisk:     "moderate",
	}
}

// quoteRoleIdentifier wraps a role name in double quotes and
// doubles any embedded double quote. Kept local to the analyzer
// package to avoid pulling the tuner package just for a one-line
// helper (the tuner's QuoteIdentifier has the same semantics).
func quoteRoleIdentifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// workMemPromotionSQL counts active work_mem hints per role. The join to
// pg_stat_statements is restricted to this database and counts distinct
// query IDs, because pg_stat_statements keys on (userid, dbid, queryid,
// toplevel): without that, hints were inflated by other databases' and
// nested-statement rows (G2-B28).
// rel is the qualified pg_stat_statements view.
func workMemPromotionSQL(rel string) string {
	return `/* pg_sage analyzer */
SELECT
    r.rolname AS role_name,
    count(DISTINCT h.queryid) AS hint_count,
    max((regexp_match(h.hint_text, 'Set\(work_mem "(\d+)MB"\)'))[1]::int) AS max_mb
FROM sage.query_hints h
JOIN ` + rel + ` s USING (queryid)
JOIN pg_roles r ON r.oid = s.userid
WHERE h.status = 'active'
  AND s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND h.hint_text ~ 'Set\(work_mem "\d+MB"\)'
GROUP BY r.rolname
HAVING count(DISTINCT h.queryid) >= $1
ORDER BY r.rolname`
}
