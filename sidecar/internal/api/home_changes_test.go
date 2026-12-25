package api

import (
	"strings"
	"testing"
)

// Pure projection of a per-database snapshot. No shared mutable inputs.
func TestHomeDistinguishesDecisionsFromIssues(t *testing.T) {
	t.Parallel()
	row := viewStatus("shop east")
	row.Status.PendingChanges = 2
	got := homeDatabase(row)
	if got.Pending != 2 || !strings.Contains(got.Sentence, "2 changes") ||
		got.Link != "#/changes?database=shop+east" || got.Count != 0 {
		t.Fatal(got)
	}
	row.Status.FindingsCritical = 1
	if got = homeDatabase(row); got.State != "act_now" || got.Pending != 2 {
		t.Fatal(got)
	}
	row.Status.Connected = false
	if got = homeDatabase(row); got.Pending != 0 || got.State != "unreachable" {
		t.Fatal(got)
	}
}

func TestHomeNeverInfersNoIssuesFromMissingCounts(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"critical", "open", "pending"} {
		row := viewStatus("shop")
		switch name {
		case "critical":
			row.Status.FindingsCritical = -1
		case "open":
			row.Status.FindingsOpen = -1
		case "pending":
			row.Status.PendingChanges = -1
		}
		got := homeDatabase(row)
		if got.State != "cant_tell" || got.Count < 0 || got.Pending < 0 {
			t.Fatalf("missing %s count: %+v", name, got)
		}
	}
}
