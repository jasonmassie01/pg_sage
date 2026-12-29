package main

import (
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
		if format == "json" && !strings.Contains(out, `"lock_level":"EXCLUSIVE"`) {
			t.Errorf("expected structured refresh lock: %s", out)
		}
		if format == "sarif" {
			requireSARIF(t, out)
		}
	}
}
