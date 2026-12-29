package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Static formatting only. The migration tests exercise conflicting sessions.
func TestReaderTenRefreshCLI(t *testing.T) {
	t.Parallel()
	file := writeMigration(t, "REFRESH MATERIALIZED VIEW CONCURRENTLY app.mv;")
	for _, format := range []string{"json", "github", "sarif"} {
		code, out, diag := runLint(t, nil, "--static", "--pg-version", "19",
			"--format", format, "--file", file)
		if code > 1 || !strings.Contains(out, "EXCLUSIVE") || !strings.Contains(out, "wait") ||
			strings.Contains(out, "ACCESS EXCLUSIVE") {
			t.Errorf("%s missing refresh notice, exit %d: %s %s", format, code, out, diag)
		}
		if format == "json" {
			var report struct {
				Statements []struct {
					Annotations []map[string]string `json:"annotations"`
				} `json:"statements"`
			}
			err := json.Unmarshal([]byte(out), &report)
			if err != nil || len(report.Statements) != 1 || len(report.Statements[0].Annotations) != 1 {
				t.Fatalf("expected one structured refresh annotation: %s %v", out, err)
			}
			a := report.Statements[0].Annotations[0]
			if a["rule_id"] != "ddl_refresh_concurrent" || a["table"] != "app.mv" ||
				a["lock_level"] != "EXCLUSIVE" || !strings.Contains(a["description"], "wait") {
				t.Errorf("unexpected refresh lock fields: %v", a)
			}
		}
		if format == "sarif" {
			requireSARIF(t, out)
		}
	}
}
