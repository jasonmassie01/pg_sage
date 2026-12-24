package card_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/urgency"
)

func catalogue(t *testing.T) []card.Entry {
	t.Helper()
	entries, err := card.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// sampleBy returns the deadline of the sample, or nil.
func sampleBy(t *testing.T, e card.Entry) *time.Time {
	t.Helper()
	if e.Sample["by"] == "" {
		return nil
	}
	by, err := time.Parse(time.RFC3339, e.Sample["by"])
	if err != nil {
		t.Fatalf("%s: %v", e.Issue, err)
	}
	return &by
}

func fill(t *testing.T, e card.Entry, values map[string]string, by *time.Time) card.Card {
	t.Helper()
	c, err := card.Fill(e.Card, values, by)
	if err != nil {
		t.Fatalf("%s: %v", e.Issue, err)
	}
	return c
}

func TestCatalogueIsComplete(t *testing.T) {
	want := strings.Fields(`database_unreachable lock_pileup idle_transaction disk_almost_full
		id_counter no_known_backup duplicate_index unindexed_foreign_key slow_query_needs_index
		cleanup_switched_off missing_statistics blocked_cleanup old_version exposed_table
		missing_privilege change_done change_undone change_failed connections_full
		writes_will_stop deleted_rows unused_index broken_index old_backup test_restore_failed
		sync_tool_stopped copy_behind query_got_slower unsafe_writes job_failed`)
	entries := catalogue(t)
	if len(want) != 30 || len(entries) != len(want) {
		t.Fatalf("%d entries, want 30", len(entries))
	}
	titles := map[string]string{}
	for i, e := range entries {
		if e.Issue != want[i] {
			t.Errorf("entry %d is %s, want %s", i, e.Issue, want[i])
		}
		if other, dup := titles[e.Card.Title]; dup {
			t.Errorf("%s and %s have the same title", e.Issue, other)
		}
		titles[e.Card.Title] = e.Issue
	}
}

// TestEveryCard checks the card and every surface, with the sample and with
// names of 63 characters, with the horizon and with a date.
func TestEveryCard(t *testing.T) {
	date := time.Date(2027, 9, 30, 0, 0, 0, 0, time.UTC)
	for _, e := range catalogue(t) {
		long := longNames(e.Sample)
		by := sampleBy(t, e)
		checkAll(t, e.Issue, fill(t, e, e.Sample, by))
		checkAll(t, e.Issue+", long names", fill(t, e, long, by))
		if e.Card.Urgency == urgency.Plan {
			checkAll(t, e.Issue+", date", fill(t, e, long, &date))
		}
	}
}

func longNames(sample map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range sample {
		out[k] = v
	}
	for i, k := range []string{"database", "table", "parent", "app", "tool", "replica", "job"} {
		if _, ok := out[k]; ok {
			out[k] = strings.Repeat("a_very_long_name_", 4)[:62] + string(rune('a'+i))
		}
	}
	return out
}

func checkAll(t *testing.T, name string, c card.Card) {
	t.Helper()
	if err := card.Validate(c); err != nil {
		t.Errorf("%s: %v", name, err)
	}
	names := []string{c.Database, card.Short(c.Database), c.Object}
	for _, object := range strings.Split(c.Object, ", ") {
		for _, part := range strings.Split(object, ".") {
			names = append(names, part, card.Short(part))
		}
	}
	home, push := card.Home(c, time.UTC), card.Push(c, time.UTC)
	if c.Names != "" { // full index names, checked in TestIndexNamesAreOnTheCard
		home = strings.Replace(home, "\n"+c.Names+"\n", "\n", 1)
	}
	cli := card.CLI(c, time.UTC)
	if bad := card.Lint(push, names...); len(bad) > 0 && !strings.Contains(push, "…") {
		t.Errorf("%s, push: banned %v in %q", name, bad, push)
	}
	for surface, text := range map[string]string{"home": home, "cli": cli} {
		if bad := card.Lint(text, names...); len(bad) > 0 {
			t.Errorf("%s, %s: banned %v in %q", name, surface, bad, text)
		}
		if !strings.Contains(text, strings.TrimSuffix(c.Title, ".")) ||
			!strings.Contains(text, c.Todo) {
			t.Errorf("%s, %s: title or instruction is missing: %q", name, surface, text)
		}
	}
	for surface, line := range map[string]string{"push": push, "cli": cli} {
		if strings.ContainsAny(line, "\n{}") {
			t.Errorf("%s, %s: not one clean line: %q", name, surface, line)
		}
	}
	if n := utf8.RuneCountInString(push); n > card.MaxPush || !strings.Contains(push, c.Title) {
		t.Errorf("%s: push of %d characters: %q", name, n, push)
	}
	if when := card.When(c, time.UTC); when != "" && !strings.HasPrefix(home, when+": ") {
		t.Errorf("%s: home does not start with %q: %q", name, when, home)
	}
}

// TestFixCards: a card that offers a change has the SQL in Details, the fixed
// answers and an undo sentence. The two changes that cannot be undone name the
// act on the button and ask once more.
func TestFixCards(t *testing.T) {
	fixes := 0
	final := map[string]string{"cleanup_switched_off": "Turn cleanup on",
		"broken_index": "Remove that index"}
	for _, e := range catalogue(t) {
		c := fill(t, e, e.Sample, nil)
		if len(c.Buttons) == 0 {
			t.Errorf("%s has no button", e.Issue)
			continue
		}
		if c.Buttons[0].Do != "approve" {
			continue
		}
		fixes++
		label, named := final[e.Issue]
		if !named {
			label = "Do it"
		}
		if c.Buttons[0].Label != label || c.Buttons[1].Label != "Not now" ||
			(c.Buttons[0].Confirm != nil) != named || len(c.Details.SQL) == 0 ||
			c.Undo == "" || c.Object == "" {
			t.Errorf("%s: incomplete fix card: %+v", e.Issue, c)
		}
	}
	if fixes != 11 {
		t.Errorf("%d fix cards, want 11", fixes)
	}
}

// TestActNowAnswers: no "Never" on an Act now card, and no "Not now" on a
// pile-up that can be ended.
func TestActNowAnswers(t *testing.T) {
	for _, e := range catalogue(t) {
		for _, b := range e.Card.Buttons {
			if e.Card.Urgency == urgency.Now && b.Do == "never" ||
				e.Issue == "lock_pileup" && b.Do == "later" {
				t.Errorf("%s offers %q", e.Issue, b.Label)
			}
		}
	}
}

// TestUrgencyAgrees feeds the sample facts to the urgency rules: the card and
// the rule must say the same.
func TestUrgencyAgrees(t *testing.T) {
	const gb = 1 << 30
	at := time.Date(2026, 12, 22, 13, 12, 0, 0, time.UTC)
	hours := func(n int) time.Duration { return time.Duration(n) * time.Hour }
	facts := map[string]urgency.Fact{
		"database_unreachable": urgency.Unreachable{Since: at},
		"lock_pileup":          urgency.LockWait{Waiters: 5, Longest: 6 * time.Minute},
		"idle_transaction":     urgency.IdleWork{Idle: 42 * time.Minute},
		"disk_almost_full":     urgency.Disk{Free: 17 * gb, PerDay24h: 10 * gb},
		"id_counter": urgency.Counter{Last: 1_900_000_000,
			Columns: []urgency.Column{{Name: "id", Type: "integer"}}},
		"no_known_backup":        urgency.Backup{},
		"duplicate_index":        urgency.DuplicateIndex{Bytes: 2_700_000},
		"slow_query_needs_index": urgency.MissingIndex{SavedPerDay: 55 * time.Minute},
		"cleanup_switched_off":   urgency.CleanupOff{},
		"missing_statistics":     urgency.MissingStatistics{Rows: 400_000},
		"blocked_cleanup":        urgency.IdleWork{Idle: hours(9)},
		"old_version": urgency.Support{
			Ends: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)},
		"exposed_table":     urgency.Exposed{ToStrangers: true},
		"connections_full":  urgency.Connections{Used: 100, Max: 100},
		"writes_will_stop":  urgency.RowAge{Age: 1_900_000_000, PerDay: 12e6, StartsAt: 2e8},
		"old_backup":        urgency.Backup{LastGood: at.Add(-hours(96)), MaxAge: hours(26)},
		"sync_tool_stopped": urgency.Slot{Retained: 38 * gb, Disk: urgency.Disk{Free: 90 * gb}},
		"unsafe_writes":     urgency.UnsafeWrites{},
		"broken_index":      urgency.Upkeep{Why: "No search uses this index."},
	}
	checked := 0
	for _, e := range catalogue(t) {
		fact, ok := facts[e.Issue]
		if !ok {
			continue
		}
		checked++
		got, by, _, why := urgency.Of(urgency.Signal{At: at, Fact: fact})
		if got != e.Card.Urgency {
			t.Errorf("%s: the card says %q, the rule %q (%s)", e.Issue, e.Card.Urgency, got, why)
		}
		want := sampleBy(t, e)
		if want != nil && (by == nil || by.Sub(*want).Abs() > 24*time.Hour) {
			t.Errorf("%s: the sample date is %s, the rule gives %v", e.Issue, want, by)
		}
	}
	if checked != len(facts) {
		t.Errorf("checked %d facts of %d", checked, len(facts))
	}
}

func TestFill(t *testing.T) {
	e := catalogue(t)[0]
	if _, err := card.Fill(e.Card, map[string]string{"database": "shop"}, nil); err == nil ||
		!strings.Contains(err.Error(), "{duration}") {
		t.Errorf("a missing value must be named, got %v", err)
	}
	if _, err := card.Fill(e.Card, map[string]string{"database": " ", "duration": "1 minute",
		"error": "x"}, nil); err == nil || !strings.Contains(err.Error(), "{database}") {
		t.Errorf("a blank value must be named, got %v", err)
	}
	before := e.Card.Title
	fill(t, e, e.Sample, nil)
	if e.Card.Title != before || !strings.Contains(before, "{database}") {
		t.Error("filling a card changed the template")
	}
}

// TestSizes logs what the texts really measure; the README quotes it.
func TestSizes(t *testing.T) {
	var top card.Size
	push, cli, total := 0, 0, 0
	for _, e := range catalogue(t) {
		c := fill(t, e, e.Sample, sampleBy(t, e))
		s := card.Measure(c)
		total += s.Words
		top.TitleWords = max(top.TitleWords, s.TitleWords)
		top.TitleRunes = max(top.TitleRunes, s.TitleRunes)
		top.Words = max(top.Words, s.Words)
		top.Sentences = max(top.Sentences, s.Sentences)
		top.LongestSentence = max(top.LongestSentence, s.LongestSentence)
		top.Grade = max(top.Grade, s.Grade)
		push = max(push, utf8.RuneCountInString(card.Push(c, time.UTC)))
		cli = max(cli, utf8.RuneCountInString(card.CLI(c, time.UTC)))
	}
	t.Logf("largest: %+v, push %d, CLI %d, mean words %.1f", top, push, cli, float64(total)/30)
	if top.Words < 40 || top.Words > card.MaxWords {
		t.Errorf("largest card has %d words", top.Words)
	}
}
