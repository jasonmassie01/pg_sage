package permission_test

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/permission"
)

func TestEarlierAnswer(t *testing.T) {
	const tell, ask, run = permission.Tell, permission.Ask, permission.Run
	later := today.Add(time.Second)
	for name, c := range map[string]struct {
		earlier permission.Earlier
		verdict permission.Verdict
		reason  permission.Reason
	}{
		"nothing said":              {permission.Earlier{}, run, ""},
		"nothing said, more urgent": {permission.Earlier{Rose: true}, run, ""},
		"not now": {permission.Earlier{Said: permission.NotNow, Until: later},
			tell, permission.SaidNotNow},
		"not now, just over": {permission.Earlier{Said: permission.NotNow, Until: today},
			ask, permission.YouDecided},
		"not now, long over": {permission.Earlier{Said: permission.NotNow, Until: ago(90 * day)},
			ask, permission.YouDecided},
		"not now, more urgent": {permission.Earlier{Said: permission.NotNow, Until: later,
			Rose: true}, ask, permission.MoreUrgent},
		"not now, over, then more urgent": {permission.Earlier{Said: permission.NotNow,
			Until: ago(day), Rose: true}, ask, permission.MoreUrgent},
		"never": {permission.Earlier{Said: permission.Never}, tell, permission.SaidNever},
		"never, more urgent": {permission.Earlier{Said: permission.Never, Rose: true},
			ask, permission.MoreUrgent},
		"cancelled": {permission.Earlier{Said: permission.Cancelled}, ask, permission.YouDecided},
		"cancelled, more urgent": {permission.Earlier{Said: permission.Cancelled, Rose: true},
			ask, permission.YouDecided},
		"brought back": {permission.Earlier{Said: permission.BroughtBack, Until: later},
			ask, permission.YouDecided},
		"never, now critical": {permission.Earlier{Said: permission.Never, Rose: true,
			Critical: true}, run, ""},
		"not now, now critical": {permission.Earlier{Said: permission.NotNow, Until: later,
			Rose: true, Critical: true}, run, ""},
		"an answer nobody listed": {permission.Earlier{Said: "maybe"}, ask, permission.YouDecided},
	} {
		if v, r := c.earlier.Highest(today); v != c.verdict || r != c.reason {
			t.Errorf("%s: %s %q, want %s %q", name, v, r, c.verdict, c.reason)
		}
	}
}

// TestNotNowInTheLearningWeek: an index is asked about on day 5 and put off. On
// day 12 the permission alone would start it; the earlier answer makes it ask.
func TestNotNowInTheLearningWeek(t *testing.T) {
	in := calm(permission.ActFor, permission.IndexAdd)
	in.LearningDay = 12
	if d := permission.Decide(in); d.Verdict != permission.Run {
		t.Fatalf("day 12 without an answer: %s", d.Verdict)
	}
	said := permission.Earlier{Said: permission.NotNow, Until: ago(7 * day).Add(card.NotNow("tidy"))}
	if v, r := said.Highest(today); v != permission.Ask || r != permission.YouDecided {
		t.Errorf("day 12 after Not now on day 5: %s %q", v, r)
	}
}

// TestWords holds the texts for an earlier answer to the same rules as the others.
func TestWords(t *testing.T) {
	seen := map[string]bool{}
	fill := strings.NewReplacer("{date}", "3 Jan", "{object}", "orders")
	for _, r := range append(permission.Reasons(), permission.SaidNotNow, permission.SaidNever,
		permission.YouDecided, permission.MoreUrgent) {
		text, fix := permission.Words(r)
		both := fill.Replace(text + " " + fix)
		if text == "" || fix == "" || seen[text] {
			t.Errorf("%s: %q, %q is empty or used twice", r, text, fix)
		}
		seen[text] = true
		both = strings.Replace(both, "{day}", "4", 1)
		if bad := card.Lint(both); len(bad) > 0 || card.Grade(both) > card.MaxGrade {
			t.Errorf("%s: banned %v, grade %.1f: %q", r, bad, card.Grade(both), both)
		}
	}
	if text, _ := permission.Words(permission.MoreUrgent); text !=
		"This got more urgent since you answered, so pg_sage asks again." {
		t.Errorf("more urgent: %q", text)
	}
	if text, fix := permission.Words("nobody"); text != "" || fix != "" {
		t.Errorf("an unknown reason has words: %q, %q", text, fix)
	}
}
