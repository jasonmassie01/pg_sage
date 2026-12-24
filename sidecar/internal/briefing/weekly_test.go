package briefing

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/card"
)

func TestWeeklyKeepsOpenWorkAndNeverClaimsAnIncompleteCheckIsClear(t *testing.T) {
	input := DigestInput{Database: "shop", Window: Window{End: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}, Inbox: &InboxCounts{}}
	view := WeeklyHome{State: "issues", Sentence: "There are open issues on shop.",
		Issues: []card.Card{{Database: "shop", Title: "Check the slow query", Todo: "Review the query."}}, Total: 1}
	d := BuildWeekly(view, input)
	if d.Empty() || !strings.Contains(d.Text(), "Check the slow query") || !strings.Contains(d.Text(), "Review the query.") || d.Headline != view.Sentence {
		t.Fatalf("%+v", d)
	}
	view.Issues = nil
	view.State, view.Sentence = "watching", "No open issues reported on shop."
	view.Partial = true
	failed := BuildWeekly(view, input)
	if !failed.Counts.Incomplete || strings.Contains(failed.Text(), "No open issues") ||
		strings.Contains(failed.Headline, "all clear") {
		t.Fatalf("%+v", failed)
	}
	view.Partial, view.Total = false, 0
	quiet := BuildWeekly(view, input)
	if quiet.Empty() || quiet.Headline != view.Sentence {
		t.Fatalf("suppressed quiet week: %+v", quiet)
	}
}

func TestWeeklyKeysCoverScopeAndWeekEvenAcrossAYear(t *testing.T) {
	monday := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	key := weeklyKey("shop", monday)
	if key == "" || weeklyKey("shop", monday.Add(36*time.Hour)) != key ||
		weeklyKey("sales", monday) == key || weeklyKey("shop", monday.AddDate(0, 0, 7)) == key {
		t.Fatalf("wrong deduplication key %q", key)
	}
}
