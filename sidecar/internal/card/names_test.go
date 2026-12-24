package card_test

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/urgency"
)

func entry(t *testing.T, issue string) card.Entry {
	t.Helper()
	for _, e := range catalogue(t) {
		if e.Issue == issue {
			return e
		}
	}
	t.Fatalf("%s is not in the catalogue", issue)
	return card.Entry{}
}

// TestIndexNamesAreOnTheCard: whoever says yes to a change of an index reads its
// full name first, also one of 63 characters. The line adds no words to the 50.
func TestIndexNamesAreOnTheCard(t *testing.T) {
	want := map[string]string{
		"duplicate_index":        "Removes {index}, keeps {keep}.",
		"unindexed_foreign_key":  "Adds {index}.",
		"slow_query_needs_index": "Adds {index}.",
		"unused_index":           "Removes {index}.",
		"broken_index":           "Removes {index}.",
	}
	for _, e := range catalogue(t) {
		if e.Card.Names != want[e.Issue] {
			t.Errorf("%s: names %q, want %q", e.Issue, e.Card.Names, want[e.Issue])
		}
		if e.Card.Names == "" {
			continue
		}
		values := longNames(e.Sample)
		values["index"] = strings.Repeat("i", 63)
		values["keep"] = strings.Repeat("k", 63)
		c := fill(t, e, values, nil)
		line := strings.NewReplacer("{index}", values["index"], "{keep}", values["keep"]).
			Replace(want[e.Issue])
		if c.Names != line || !strings.Contains(card.Home(c, time.UTC), "\n"+line+"\n[") {
			t.Errorf("%s: %q is not above the buttons", e.Issue, line)
		}
		if err := card.Validate(c); err != nil {
			t.Errorf("%s: %v", e.Issue, err)
		}
		with := card.Measure(c)
		c.Names = ""
		if card.Measure(c) != with {
			t.Errorf("%s: the names count towards the words", e.Issue)
		}
		if err := card.Validate(c); err == nil || !strings.Contains(err.Error(), values["index"]) {
			t.Errorf("%s without its names: %v", e.Issue, err)
		}
	}
}

// TestSureRow: only a text about certainty is called "How sure". A text without
// its value is left out, never printed with a gap.
func TestSureRow(t *testing.T) {
	want := map[string]string{
		"unindexed_foreign_key": "Expected with the index: under 1 ms instead of 12 ms (estimate).",
		"duplicate_index":       "Sure: both copies are the same in every part.",
		"cleanup_switched_off": "Sure: the setting is off for this table. " +
			"Somebody turned it off by hand, perhaps for a big load.",
		"lock_pileup":          "Postgres names this session as the cause.",
		"database_unreachable": "pg_sage itself is running and has a network connection.",
	}
	known, other := 0, 0
	for _, e := range catalogue(t) {
		label, text := e.SureRow(e.Sample)
		wantLabel, wantText := "How sure", want[e.Issue]
		if wantText == "" {
			wantLabel, wantText = "Good to know", fill(t, e, e.Sample, nil).Sure
		}
		if wantText == "" {
			wantLabel = ""
		}
		if label != wantLabel || text != wantText {
			t.Errorf("%s: %q %q, want %q %q", e.Issue, label, text, wantLabel, wantText)
		}
		switch label {
		case "How sure":
			known++
		case "Good to know":
			other++
		}
		names := []string{e.Sample["database"], e.Sample["table"]}
		if bad := card.Lint(text, names...); len(bad) > 0 || card.Grade(text) > card.MaxGrade {
			t.Errorf("%s: banned %v, grade %.1f: %q", e.Issue, bad, card.Grade(text), text)
		}
	}
	if known != len(want) || other < 10 {
		t.Errorf("%d rows say how sure, %d are good to know", known, other)
	}
	e := entry(t, "unindexed_foreign_key")
	delete(e.Sample, "before")
	if label, text := e.SureRow(e.Sample); label != "Good to know" ||
		text != "It needs about 9 MB and does not block your app." {
		t.Errorf("without the time before: %q %q", label, text)
	}
	if label, text := e.SureRow(nil); label != "" || text != "" {
		t.Errorf("without any value: %q %q", label, text)
	}
}

// TestCleanupCardTellsTheWayBack: pg_sage refuses the reverse, the person can do
// it, so the promised command has to be in Details.
func TestCleanupCardTellsTheWayBack(t *testing.T) {
	e := entry(t, "cleanup_switched_off")
	c := fill(t, e, e.Sample, nil)
	want := []string{`ALTER TABLE "public"."orders" SET (autovacuum_enabled = true);`,
		`-- turn it off again: ALTER TABLE "public"."orders" SET (autovacuum_enabled = false);`}
	if len(c.Details.SQL) != 2 || c.Details.SQL[0] != want[0] || c.Details.SQL[1] != want[1] {
		t.Errorf("SQL %q, want %q", c.Details.SQL, want)
	}
	if !strings.HasSuffix(c.Undo, "but you can: the command is in Details.") || c.Sure == "" {
		t.Errorf("undo %q, sure %q", c.Undo, c.Sure)
	}
}

// TestPileUpNamesTheHolder: a person decides about lost work by whose work it is.
func TestPileUpNamesTheHolder(t *testing.T) {
	e := entry(t, "lock_pileup")
	for _, app := range []string{"nightly_report", "A program without a name (user web_app)"} {
		e.Sample["app"] = app
		c := fill(t, e, e.Sample, nil)
		if !strings.Contains(c.Effect, app+" has held it for 6 minutes") {
			t.Errorf("the holder is missing: %q", c.Effect)
		}
		if err := card.Validate(c); err != nil {
			t.Errorf("%s: %v", app, err)
		}
	}
}

// TestUndoIsAQuestionUnderWatch: under "Watch only" pg_sage takes nothing back
// by itself. The two texts of chapter 02, section 11, that offer it obey the rules.
func TestUndoIsAQuestionUnderWatch(t *testing.T) {
	undo := card.Button{Label: "Undo", Do: "undo"}
	later := card.Button{Label: "Not now", Do: "later"}
	hurt := card.Card{ID: "change_hurt:{database}:{change}", Kind: card.Change,
		Database: "{database}", Title: "The change to {table} made things slower",
		Effect: "It made writes {percent}% slower.", Todo: "Press Undo to take it back.",
		Who: card.You, Object: "{schema}.{table}", Names: "Removes {index}.",
		Buttons: []card.Button{undo, later, {Label: "Show details", Do: "open"}}}
	unused := hurt
	unused.Kind, unused.Urgency = card.Issue, urgency.Tidy
	unused.Title = "The new index on {table} is not used"
	unused.Effect = "No search used it in {duration}."
	unused.Buttons = []card.Button{undo, later, {Label: "Never for this table", Do: "never"}}
	values := longNames(map[string]string{"database": "shop", "schema": "public",
		"table": "orders", "index": "orders_note_idx", "percent": "18", "duration": "3 days",
		"change": "1204"})
	for _, template := range []card.Card{hurt, unused} {
		c, err := card.Fill(template, values, nil)
		if err != nil {
			t.Fatal(err)
		}
		checkAll(t, template.Title, c)
	}
}

// TestUnusedAfterAMonthEnd: the example is not shorter than the rule allows.
func TestUnusedAfterAMonthEnd(t *testing.T) {
	const window = 35 // default of analyzer.unused_index_window_days
	e := entry(t, "unused_index")
	m := regexp.MustCompile(`^Nothing here used it in (\d+) days\.$`).
		FindStringSubmatch(fill(t, e, e.Sample, nil).Sure)
	if m == nil {
		t.Fatal("the card does not print the number of days")
	}
	if days, err := strconv.Atoi(m[1]); err != nil || days < window {
		t.Errorf("%s days, want at least %d", m[1], window)
	}
}
