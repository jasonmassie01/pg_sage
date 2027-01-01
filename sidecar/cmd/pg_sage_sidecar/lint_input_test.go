package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// The CLI helper is used serially. Static review never needs a database.
// Both a note and a real statement hazard can coexist with a broken input.
func TestLintInputIncomplete(t *testing.T) {
	const view = "REFRESH MATERIALIZED VIEW CONCURRENTLY app.daily_sales;"
	const hazard = "ALTER TABLE app.t ALTER COLUMN v TYPE bigint;"
	for _, tc := range []struct {
		name, sql    string
		broken, note bool
	}{
		{"comment", "/* unfinished", true, false},
		{"annotation", view + " /* unfinished", true, true},
		{"another hazard", hazard + " /* unfinished", true, false},
		{"multiple", view + "\n" + hazard + " /* unfinished", true, true},
		{"closed", view + " /* ok */", false, true},
		{"clean", "CREATE TABLE app.clean (id int);", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := writeMigration(t, tc.sql)
			args := []string{"--static", "--pg-version", "19", "--format", "sarif", "--file", file}
			code, out, stderr := runLint(t, nil, args...)
			if code == 3 || tc.broken && code == 0 {
				t.Fatalf("wrong verdict %d stderr=%q output=%s", code, stderr, out)
			}
			requireSARIF(t, out)
			var log sarifLog
			if err := json.Unmarshal([]byte(out), &log); err != nil {
				t.Fatal(err)
			}
			checkInputResults(t, log.Runs[0].Results, tc.broken, tc.note)
			args[4] = "github"
			exit, text, _ := runLint(t, nil, args...)
			warning := "::warning file="
			if exit != code || tc.broken && (!strings.Contains(text, warning) ||
				!strings.Contains(text, "title=pg_sage migration_review::")) {
				t.Errorf("missing input warning or changed exit %d: %s", exit, text)
			}
		})
	}
}

func checkInputResults(t *testing.T, results []sarifResult, broken, note bool) {
	t.Helper()
	warnings, notes := 0, 0
	for _, r := range results {
		if r.RuleID == "migration_review" {
			warnings++
			if r.Level != "warning" || !strings.Contains(r.Message.Text, "tokenized") ||
				!strings.Contains(r.Message.Text, "comment") {
				t.Errorf("wrong input message: %+v", r)
			}
		}
		if r.RuleID == "ddl_refresh_concurrent" && r.Level == "note" {
			notes++
		}
	}
	if (warnings == 1) != broken || warnings > 1 || (notes == 1) != note || notes > 1 {
		t.Errorf("input warning=%v refresh note=%v, got %+v", broken, note, results)
	}
}
