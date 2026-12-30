package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// Each call has an independent buffer. The JSON contract is checked alongside
// the command writer and actual source-copy rehearsal.
func TestUpgradeCopyRunbookNames(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	check := upgradecheck.Check{ID: "U5", Title: "Collations", Status: upgradecheck.Warn,
		Total: 2, Rows: []upgradecheck.Row{
			{"name": "terms", "qualified": "east.terms", "kind": "collation",
				"recorded": "4", "actual": "7", "unused": "unrelated"},
			{"name": "terms", "qualified": "west.terms", "kind": "collation",
				"recorded": "5", "actual": "8"},
		}}
	printPlanCheck(&b, "Database orders", check)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "Database orders") ||
		strings.Contains(b.String(), "unrelated") {
		t.Fatalf("ambiguous details: %s", b.String())
	}
	for i, want := range [][]string{{"east.terms", "recorded", "4", "actual", "7"},
		{"west.terms", "recorded", "5", "actual", "8"}} {
		for _, part := range want {
			if !strings.Contains(lines[i+1], part) {
				t.Errorf("missing %q in %q", part, lines[i+1])
			}
		}
	}
}

func TestUpgradeCopyRunbookVersionGap(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	c := upgradecheck.Check{ID: "U5", Status: upgradecheck.Warn, Total: 2, Incomplete: true,
		Rows: []upgradecheck.Row{
			{"kind": "database", "name": "orders", "recorded": "4.2", "actual": ""},
			{"kind": "collation", "qualified": "app.terms", "recorded": "", "actual": "6.3"},
		}}
	printPlanCheck(&out, "Database orders", c)
	for _, s := range []string{`recorded "4.2"`, `actual "unavailable"`, `qualified "app.terms"`,
		`recorded "unavailable"`, `actual "6.3"`} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("missing %q: %s", s, out.String())
		}
	}
}

func TestUpgradeCopyRunbookLimits(t *testing.T) {
	t.Parallel()
	for _, status := range []upgradecheck.Status{upgradecheck.Pass, upgradecheck.Warn} {
		var out bytes.Buffer
		line := "database: PostgreSQL 14 records no database collation version"
		c := upgradecheck.Check{ID: "U5", Status: status, Skipped: []string{line}}
		printPlanCheck(&out, "Database orders", c)
		if strings.Count(out.String(), line) != 1 || !strings.Contains(out.String(), "orders") {
			t.Errorf("missing PG14 scope on %s: %s", status, out.String())
		}
	}
	var empty bytes.Buffer
	printPlanCheck(&empty, "Database orders", upgradecheck.Check{ID: "U5", Status: upgradecheck.Pass})
	if empty.Len() != 0 {
		t.Errorf("spurious limit with full evidence: %s", empty.String())
	}
}
