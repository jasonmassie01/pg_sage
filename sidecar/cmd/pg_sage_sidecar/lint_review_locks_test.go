package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Each call owns its files and output buffers. Live catalog failure and state
// changes are covered at the migration review boundary.
func TestReviewRefreshCLIWaitLimit(t *testing.T) {
	t.Parallel()
	const view = "CREATE OR REPLACE VIEW app.v AS SELECT 1 AS id;"
	const rule = "ddl_missing_lock_timeout"
	const advice = "No active lock wait limit"
	for _, tc := range []struct {
		prefix  string
		missing bool
	}{{"-- view\n", true}, {"SET lock_timeout=100;\n", false}} {
		file := writeMigration(t, tc.prefix+view)
		for _, format := range []string{"json", "github", "sarif"} {
			code, out, diag := runLint(t, nil, "--static", "--pg-version", "19",
				"--format", format, "--file", file)
			if code != 1 || !strings.Contains(out, "ACCESS EXCLUSIVE") ||
				strings.Contains(out, rule) != tc.missing ||
				strings.Contains(out, advice) != tc.missing {
				t.Errorf("%s wait limit missing=%v, exit %d: %s %s", format, tc.missing, code, out, diag)
			}
			if tc.missing && format == "github" &&
				!strings.Contains(out, "line=2,title=pg_sage ddl_replace_view") {
				t.Errorf("lost the original line or lock rule: %s", out)
			}
			if tc.missing && format == "sarif" {
				requireSARIF(t, out)
				var log sarifLog
				if err := json.Unmarshal([]byte(out), &log); err != nil || len(log.Runs) != 1 {
					t.Fatalf("SARIF log: %s %v", out, err)
				}
				hits := log.Runs[0].Results
				if len(hits) == 0 || hits[0].RuleID != "ddl_replace_view" || hits[0].Level != "warning" ||
					hits[0].Locations[0].PhysicalLocation.Region.StartLine != 2 ||
					strings.Count(hits[0].Message.Text, rule) != 1 {
					t.Errorf("expected wait advice with the original lock finding: %+v", hits)
				}
			}
		}
	}
}

func TestReviewRefreshCLIReadOnly(t *testing.T) {
	t.Parallel()
	const sql = "BEGIN READ ONLY;\nREFRESH MATERIALIZED VIEW CONCURRENTLY app.daily_sales;\nCOMMIT"
	file := writeMigration(t, sql)
	for _, format := range []string{"json", "github", "sarif"} {
		code, out, diag := runLint(t, nil, "--static", "--pg-version", "19",
			"--format", format, "--file", file)
		if code != 1 || !strings.Contains(out, "EXCLUSIVE") ||
			strings.Contains(out, "ACCESS EXCLUSIVE") ||
			!strings.Contains(out, "read-write") || !strings.Contains(out, "app.daily_sales") {
			t.Errorf("%s expected review with read-write advice, exit %d: %s %s", format, code, out, diag)
		}
	}
}
