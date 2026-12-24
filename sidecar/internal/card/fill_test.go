package card_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/card"
)

var singular = regexp.MustCompile(
	`^[0-9][0-9.,]* ((?:waiting )?(?:minute|hour|day|session|time|second|row))s$`)

// TestOneIsSingular fills every count with one: no card may say "1 minutes".
func TestOneIsSingular(t *testing.T) {
	wrong, counts := regexp.MustCompile(`\b1 (?:waiting )?[a-z]+s\b`), 0
	for _, e := range catalogue(t) {
		values := map[string]string{}
		for k, v := range e.Sample {
			values[k] = v
			if m := singular.FindStringSubmatch(v); m != nil {
				values[k] = "1 " + m[1]
				counts++
			}
		}
		text := withQuestions(fill(t, e, values, nil))
		if bad := wrong.FindString(text); bad != "" {
			t.Errorf("%s: %q in %q", e.Issue, bad, text)
		}
	}
	if counts < 20 {
		t.Errorf("only %d counts were tried", counts)
	}
	bare := regexp.MustCompile(`\{[a-z]+\} (minute|hour|day|session|time|second|row)s?\b`)
	for _, e := range catalogue(t) {
		c := e.Card
		if bad := bare.FindString(strings.Join([]string{c.Title, c.Effect, c.Doing, c.Todo,
			c.Sure, c.Undo}, "\n")); bad != "" {
			t.Errorf("%s: the unit of %q belongs in the value", e.Issue, bad)
		}
	}
}

// withQuestions is everything a person reads before Details.
func withQuestions(c card.Card) string {
	text := card.Home(c, time.UTC)
	for _, b := range c.Buttons {
		if b.Confirm != nil {
			text += "\n" + b.Confirm.Title + "\n" + strings.Join(b.Confirm.Lines, "\n")
		}
	}
	return text
}

// TestEndingASession: every card asks in the same words, says who goes on only
// where somebody waits, and "No" is the safe answer.
func TestEndingASession(t *testing.T) {
	const lost = "What it had not saved is lost."
	asked := map[string]bool{}
	for _, e := range catalogue(t) {
		for _, one := range []bool{false, true} {
			values, lines := longNames(e.Sample), []string{lost}
			values["app"] = "nightly_report"
			if e.Issue == "lock_pileup" {
				goOn := "5 waiting sessions can go on."
				if one {
					values["freed"], goOn = "1 waiting session", "1 waiting session can go on."
				}
				lines = append(lines, goOn)
			}
			c := fill(t, e, values, nil)
			if b := c.Buttons[0]; b.Do == "end_session" {
				asked[e.Issue] = true
				if q := b.Confirm; b.Label != "End that session" || q.Yes != b.Label ||
					q.No != "No" || q.Title != "End the session of nightly_report?" ||
					!slices.Equal(q.Lines, lines) {
					t.Errorf("%s asks %+v", e.Issue, *q)
				}
				if err := card.Validate(c); err != nil {
					t.Errorf("%s: %v", e.Issue, err)
				}
			}
		}
	}
	if len(asked) != 3 {
		t.Errorf("%v end a session, want 3 cards", asked)
	}
}

// TestCheckingText: the removal of an index has its own sentence and its own
// time, every other change the common one.
func TestCheckingText(t *testing.T) {
	const want = "pg_sage watches for 7 days that nothing misses it."
	removals := 0
	for _, e := range catalogue(t) {
		sql := strings.Join(e.Card.Details.SQL, "\n")
		if !strings.HasPrefix(sql, "DROP INDEX") || e.Card.Kind != card.Issue {
			if e.Checking != "" {
				t.Errorf("%s removes no index but says %q", e.Issue, e.Checking)
			}
			continue
		}
		removals++
		if e.Checking != want || card.CheckingRemoval != want {
			t.Errorf("%s says %q", e.Issue, e.Checking)
		}
		c := fill(t, e, longNames(e.Sample), nil)
		c.Kind, c.Urgency, c.Doing = card.Change, "", e.Checking
		c.Todo, c.Who, c.Buttons = card.NothingToDo, card.PgSage, nil
		if err := card.Validate(c); err != nil {
			t.Errorf("%s while it is checked: %v", e.Issue, err)
		}
	}
	if removals != 3 {
		t.Errorf("%d cards remove an index, want 3", removals)
	}
}

// TestTwoProblemsHaveTwoIDs: two spare indexes on one table are two issues.
func TestTwoProblemsHaveTwoIDs(t *testing.T) {
	seen := map[string]string{}
	for _, e := range catalogue(t) {
		if kind, _, _ := strings.Cut(e.Card.ID, ":"); kind != e.Issue {
			t.Errorf("%s: the ID starts with %q", e.Issue, kind)
		}
		sql := strings.Join(e.Card.Details.SQL, " ")
		if e.Card.Kind == card.Issue && strings.Contains(sql, "{index}") &&
			!containsAny(e.Card.ID, "{index}", "{keep}", "{column}") {
			t.Errorf("%s: the ID does not say which index", e.Issue)
		}
		if e.Card.Kind == card.Change && !strings.Contains(e.Card.ID, "{change}") {
			t.Errorf("%s: the ID does not say which change", e.Issue)
		}
		id := fill(t, e, e.Sample, nil).ID
		if other, dup := seen[id]; dup {
			t.Errorf("%s and %s have the same ID %q", e.Issue, other, id)
		}
		seen[id] = e.Issue
	}
}

func containsAny(s string, parts ...string) bool {
	return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(s, p) })
}

// TestDuplicateIsNamedByTheCopyThatStays: which copy goes can change, the
// problem stays the same.
func TestDuplicateIsNamedByTheCopyThatStays(t *testing.T) {
	for _, e := range catalogue(t) {
		if e.Issue != "duplicate_index" {
			continue
		}
		c := fill(t, e, e.Sample, nil)
		if !strings.HasSuffix(c.ID, "."+e.Sample["keep"]) ||
			strings.Contains(c.ID, e.Sample["index"]) {
			t.Errorf("ID %q does not name the copy that stays", c.ID)
		}
		if sql := c.Details.SQL[0]; !strings.Contains(sql, e.Sample["index"]) ||
			strings.Contains(sql, e.Sample["keep"]) {
			t.Errorf("the SQL removes the wrong copy: %q", sql)
		}
		return
	}
	t.Error("no duplicate_index in the catalogue")
}

// TestConfirmIsFilled: the second question gets the values, and the template
// keeps its placeholders.
func TestConfirmIsFilled(t *testing.T) {
	asked := 0
	for _, e := range catalogue(t) {
		c := fill(t, e, longNames(e.Sample), nil)
		for i, b := range c.Buttons {
			template := e.Card.Buttons[i].Confirm
			if b.Confirm == nil {
				continue
			}
			asked++
			if template == b.Confirm || len(template.Lines) != len(b.Confirm.Lines) {
				t.Errorf("%s: the question is shared with the template or lost lines", e.Issue)
			}
		}
	}
	if asked != 5 {
		t.Errorf("%d cards ask once more, want 5", asked)
	}
	question := card.Confirm{Title: "End {app}?", Lines: []string{"It is {app}."}, Yes: "End {app}",
		No: "Keep {app}"}
	template := card.Card{Buttons: []card.Button{{Confirm: &question}}}
	name := strings.Repeat("n", 30)
	c, err := card.Fill(template, map[string]string{"app": name}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, cut := c.Buttons[0].Confirm, card.Short(name)
	if got.Title != "End "+cut+"?" || got.Lines[0] != "It is "+name+"." ||
		got.Yes != "End "+cut || got.No != "Keep "+cut || question.Lines[0] != "It is {app}." {
		t.Errorf("filled %+v from %+v", *got, question)
	}
	if _, err := card.Fill(template, nil, nil); err == nil {
		t.Error("a question without its value is filled")
	}
}

// TestSQLNames: a name is quoted in SQL, cannot end it, and stays one line in
// the text.
func TestSQLNames(t *testing.T) {
	const evil = "a\"; DROP TABLE x; --\nSELECT 1\u202e"
	c := card.Card{ID: "x:{index}", Title: "{index}", Object: "public.{index}",
		Details: card.Details{SQL: []string{`DROP INDEX {schema}.{index};`, "-- undo {index}",
			"ON {table} ({column}) TO {role}", "SELECT {pid}"}}}
	values := map[string]string{"schema": "public", "index": evil, "table": "order",
		"column": "a, Group", "role": "PUBLIC", "pid": "8934"}
	got, err := card.Fill(c, values, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`DROP INDEX "public"."a""; DROP TABLE x; --` + "\nSELECT 1\u202e" + `";`,
		`-- undo "a""; DROP TABLE x; -- SELECT 1 "`, `ON "order" ("a", "Group") TO PUBLIC`,
		"SELECT 8934"}
	for i := range want {
		if got.Details.SQL[i] != want[i] {
			t.Errorf("SQL %q, want %q", got.Details.SQL[i], want[i])
		}
	}
	for _, text := range []string{got.ID, got.Title, got.Object} {
		if strings.ContainsAny(text, "\n\u202e") {
			t.Errorf("not one clean line: %q", text)
		}
	}
	for _, pid := range []string{"1); DROP TABLE x; --", "-1", "4294967296"} {
		values["pid"] = pid
		if _, err := card.Fill(c, values, nil); err == nil || !strings.Contains(err.Error(), "{pid}") {
			t.Errorf("process number %q: %v", pid, err)
		}
	}
}
