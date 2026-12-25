package api

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/mcp"
)

// Pure projection over a snapshot. Store, permissions and SQL have their own fixtures.
func TestCoreIssuesSeparateHistoryAndOpenWork(t *testing.T) {
	t.Parallel()
	rows := []cases.Case{
		{ID: "1", DatabaseName: "orders", State: cases.StateResolved, Title: "Old issue"},
		{ID: "2", DatabaseName: "orders", State: cases.StateOpen, Title: "New issue"},
		{ID: "3", DatabaseName: "other", State: cases.StateOpen, Title: "Invisible"},
	}
	r := mcp.CoreRead{Operation: "list_issues", Databases: []string{"orders"}, Limit: 1}
	view := coreIssues(rows, r)
	if len(view.Issues) != 1 || view.Issues[0].ID != "2" || view.More || len(view.Issues[0].Buttons) > 0 {
		t.Fatalf("incorrect visible issues: %+v", view)
	}
	r.State = "closed"
	if got := coreIssues(rows, r); len(got.Issues) != 1 || got.Issues[0].ID != "1" {
		t.Fatalf("missing history: %+v", got)
	}
	r.Databases = []string{}
	if len(coreIssues(rows, r).Issues) != 0 {
		t.Fatal("empty scope widened")
	}
}
