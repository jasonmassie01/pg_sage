package api

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/urgency"
)

// Projection is pure. Concurrency, per-database timeouts and grants belong to collectCases.
func TestHomeCardsUseActualIssueOrderAndNeverRestoreClosedRows(t *testing.T) {
	view := homeOverview([]fleet.DatabaseStatus{viewStatus("shop")}, "shop")
	if view.State != "watching" {
		t.Fatalf("unexpected baseline %s", view.State)
	}
	report := emptyCasesReport()
	for _, k := range []string{"a", "b", "c", "d", "e", "f"} {
		report.Cases = append(report.Cases, operatorIssue("shop", k))
	}
	report.Cases[1].State = cases.StateResolved
	report.Cases[2].State = cases.StateExpired
	report.Cases[5].Evidence[0].Detail["urgency"] = "now"
	report.Cases[4].Evidence[0].Detail["urgency"] = "plan"
	report.Cases = append(report.Cases, operatorIssue("shop", "extra"), report.Cases[0])
	enrichHome(&view, report, false)
	if view.State != "act_now" || view.TotalIssues != 5 || view.Incomplete ||
		len(view.Cards) != 4 || strings.Contains(view.Sentence, "No open") {
		t.Fatalf("stale all-clear, closed or duplicate issues: %+v", view)
	}
	if view.Cards[0].Urgency != urgency.Now || view.Cards[1].Urgency != urgency.Plan ||
		view.Cards[0].ID != report.Cases[5].ID {
		t.Fatalf("card order %+v", view.Cards)
	}
}

func TestHomeCardsRetainKnownProblemsDuringPartialReads(t *testing.T) {
	for _, failure := range []string{"deadline", "read", "truncation", "scope"} {
		t.Run(failure, func(t *testing.T) {
			view := homeOverview([]fleet.DatabaseStatus{viewStatus("shop")}, "shop")
			report := emptyCasesReport()
			report.Cases = []cases.Case{operatorIssue("shop", "kept")}
			switch failure {
			case "read":
				report.Unavailable = []casesUnavailable{{}}
			case "truncation":
				report.Truncated["shop"] = casesTruncation{}
			case "scope":
				report.Cases = append(report.Cases, operatorIssue("private", "secret"))
			}
			enrichHome(&view, report, failure == "deadline")
			if !view.Incomplete || view.State != "cant_tell" || len(view.Cards) != 1 ||
				view.Cards[0].Database != "shop" || !strings.Contains(view.Sentence, "incomplete") {
				t.Fatalf("misleading answer %+v", view)
			}
		})
	}
}

func TestHomeCardsPreserveConnectivityAndPendingChangeMessages(t *testing.T) {
	row := viewStatus("shop")
	row.Status.Connected = false
	view := homeOverview([]fleet.DatabaseStatus{row}, "shop")
	enrichHome(&view, emptyCasesReport(), true)
	if !view.Incomplete || view.State != "unreachable" || !strings.Contains(view.Sentence, "reach") {
		t.Fatalf("lost reachability %+v", view)
	}
	row.Status.Connected, row.Status.PendingChanges = true, 3
	view = homeOverview([]fleet.DatabaseStatus{row}, "shop")
	enrichHome(&view, emptyCasesReport(), false)
	if view.State != "issues" || !strings.Contains(view.Sentence, "3 changes") || view.Incomplete {
		t.Fatalf("lost changes %+v", view)
	}
}
