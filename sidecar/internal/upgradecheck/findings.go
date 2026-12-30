package upgradecheck

import (
	"fmt"
	"maps"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

// Record each evaluated identity, including passes that can close an older
// finding. Do not append to a shared report's backing array.
func (r Report) observedChecks() []Check {
	checks := r.Checks[:len(r.Checks):len(r.Checks)]
	if r.PG19Objects != nil {
		checks = append(checks, *r.PG19Objects)
	}
	if s := r.ClusterSettings; s != nil {
		checks = append(checks, s.dailyCheck())
	}
	return checks
}

// Findings turns each check that does not pass into an upgrade_readiness
// finding. A block is a warning (the upgrade would fail, nothing is down);
// warn and unknown are info. The identifier names the source, target and
// check, so the same check's next run updates or resolves its finding.
// No finding carries SQL: the case is advisory, pg_sage never acts on it.
func Findings(r Report) []analyzer.Finding {
	var out []analyzer.Finding
	for _, c := range r.observedChecks() {
		if c.Status == Pass {
			continue
		}
		out = append(out, finding(r, c))
	}
	return out
}

func checkIdentityKey(r Report, id string) string {
	return fmt.Sprintf("PostgreSQL %d to %d via %s: %s", r.SourceMajor, r.Target.Major,
		r.Target.Method, id)
}

func finding(r Report, c Check) analyzer.Finding {
	sev := "info"
	if c.Status == Block {
		sev = "warning"
	}
	rows := make([]any, len(c.Rows))
	for i, row := range c.Rows {
		m := make(map[string]any, len(row))
		for k, v := range row {
			m[k] = v
		}
		rows[i] = m
	}
	detail := map[string]any{"check": c.ID, "status": string(c.Status), "reason": c.Reason,
		"rows": rows, "total": c.Total, "source_major": r.SourceMajor,
		"target_major": r.Target.Major, "method": r.Target.Method,
		"provider": r.Target.Provider}
	if len(c.Totals) != 0 {
		detail["totals"] = maps.Clone(c.Totals)
	}
	if c.Incomplete {
		detail["incomplete"] = true
	}
	if c.SQLState != "" {
		detail["sqlstate"] = c.SQLState
	}
	if len(c.Skipped) > 0 {
		detail["skipped"] = c.Skipped
	}
	return analyzer.Finding{Category: Category, Severity: sev, ObjectType: "server",
		ObjectIdentifier: checkIdentityKey(r, c.ID),
		Title: fmt.Sprintf("Upgrade to PostgreSQL %d: %s (%s)", r.Target.Major, c.Title,
			c.Status),
		Detail: detail, Recommendation: c.Reason}
}
