package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Serial CLI invocations share output helpers. A summary alone cannot put a
// review note at the offending line in a pull request.
func TestReaderEightLintTransaction(t *testing.T) {
	file := writeMigration(t, "BEGIN;\r\nCREATE INDEX CONCURRENTLY ix ON app.t(id);\r\nCOMMIT")
	code, out, stderr := runLint(t, nil, "--static", "--format", "sarif", "--file", file)
	requireSARIF(t, out)
	var report sarifLog
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 1 ||
		len(report.Runs) != 1 || len(report.Runs[0].Results) != 1 {
		t.Errorf("wanted transaction warning, exit=%d err=%v %q %s", code, err, stderr, out)
	} else {
		result := report.Runs[0].Results[0]
		if result.Level != "warning" || len(result.Locations) != 1 ||
			result.Locations[0].PhysicalLocation.Region.StartLine != 2 ||
			!strings.Contains(strings.ToLower(result.Message.Text), "transaction") {
			t.Errorf("missing corrective line: %+v", result)
		}
	}
	code, out, _ = runLint(t, nil, "--static", "--format", "github", "--file", file)
	if code != 1 || !strings.Contains(out, "line=2,") ||
		!strings.Contains(strings.ToLower(out), "transaction") {
		t.Errorf("missing GitHub line warning: exit=%d %s", code, out)
	}
}
