package checkup

import (
	"fmt"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/backup"
)

type Receipt struct {
	Reason  string    `json:"reason,omitempty"`
	State   string    `json:"state"`
	At      time.Time `json:"at"`
	Expires time.Time `json:"expires"`
}

type Issue struct {
	ID       string
	Category string
	Title    string
	Note     bool
	Aside    bool
}

type Input struct {
	Now        time.Time
	Offline    bool
	Incomplete bool
	Receipts   map[string]Receipt
	Issues     []Issue
	Backup     backup.State
}

type Check struct {
	Spec
	State     string     `json:"state"`
	Text      string     `json:"text"`
	Fix       string     `json:"fix,omitempty"`
	Notes     []string   `json:"notes,omitempty"`
	Issues    []string   `json:"issue_ids,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}
type Area struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	State  string  `json:"state"`
	Checks []Check `json:"checks"`
}
type Report struct {
	Sentence  string     `json:"sentence"`
	Areas     []Area     `json:"areas"`
	Unknown   int        `json:"cant_tell"`
	ToFix     int        `json:"to_fix"`
	OK        int        `json:"ok"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	Running   bool       `json:"running"`
	Run       Run        `json:"run"`
	Since     *Changes   `json:"since,omitempty"`
}

func Build(in Input) Report {
	var r Report
	checks := map[string]*Check{}
	areas := map[string][]*Check{}
	for _, s := range Specs() {
		c := assess(in, s)
		if in.Incomplete && c.State == "ok" {
			c.State, c.Text = "cant_tell", "The issue list is incomplete."
			c.Fix = "Check collection access and try again."
		}
		areas[s.Area] = append(areas[s.Area], &c)
		for _, id := range s.Conditions {
			checks[id] = &c
		}
	}
	seen := map[string]bool{}
	for _, i := range in.Issues {
		if in.Offline || i.ID == "" || seen[i.ID] || i.Category == "agent_ask" {
			continue
		}
		seen[i.ID] = true
		c := checks[ruleOf(i.Category)]
		if c == nil {
			if i.Note {
				continue
			}
			a := issueArea(i.Category)
			c = &Check{Spec: Spec{ID: "issue:" + i.ID, Area: a, Name: i.Title}}
			areas[a] = append(areas[a], c)
		}
		if i.Note {
			c.Notes = append(c.Notes, i.Title)
			continue
		}
		if len(c.Issues) == 0 {
			c.Text = i.Title
		}
		c.State, c.Fix = "to_fix", "Open the issue for the next step."
		if i.Aside {
			c.Notes = append(c.Notes, "You set this aside.")
		}
		c.Issues = append(c.Issues, i.ID)
	}
	for _, name := range areaOrder {
		r.addArea(name, areas[name])
	}
	r.Sentence = r.summary()
	return r
}

// ruleOf is the rule of a family ("agent_posture:AP-03"), which is how a
// check names it.
func ruleOf(category string) string {
	return strings.TrimPrefix(strings.TrimPrefix(category, "schema_lint:"), "agent_posture:")
}

func issueArea(category string) string {
	for _, p := range []struct{ word, area string }{
		{"index", "tables"}, {"table", "tables"}, {"backup", "backups"}, {"slot", "space"},
		{"disk", "space"}, {"xid", "space"}, {"query", "speed"}, {"connection", "speed"},
		{"lock", "speed"}, {"role", "safety"}, {"access", "safety"}, {"agent", "safety"}} {
		if strings.Contains(category, p.word) {
			return p.area
		}
	}
	return "postgres"
}

func assess(in Input, s Spec) Check {
	c := Check{Spec: s, State: "cant_tell", Text: "No current result for this check.",
		Fix: "Check collection access and run the check again."}
	if in.Offline {
		c.Text, c.Fix = "The database could not be reached.", "Reconnect the database and check again."
		return c
	}
	if s.ID == "backup" {
		return assessBackup(c, in)
	}
	var result Receipt
	for _, name := range s.Conditions {
		v := in.Receipts[name]
		if v.At.After(result.At) {
			result = v
		}
	}
	if result.At.IsZero() || result.At.After(in.Now) {
		return c
	}
	c.CheckedAt = &result.At
	if !result.Expires.After(in.Now) {
		c.Text = "The last result is out of date."
		return c
	}
	if result.State != "success" && result.State != "attention" && explainMissing(&c, result.Reason) {
		return c
	}
	switch result.State {
	case "not_possible_here":
		c.State, c.Text, c.Fix = "not_needed", "This check does not apply here.", ""
	case "success":
		c.State, c.Text, c.Fix = "ok", "No issue found.", ""
	case "disabled":
		c.Text, c.Fix = "This check is off.", "Review the collection settings."
	case "failed":
		c.Text = "The last check did not finish."
	case "learning":
		c.Text, c.Fix = "More measurements are needed.", "Wait for another collection cycle."
	case "attention":
		c.State, c.Text, c.Fix = "to_fix", "This check found a problem.", "Review the evidence."
	}
	return c
}

func assessBackup(c Check, in Input) Check {
	if in.Backup.Text != "" {
		c.Text = in.Backup.Text
	}
	switch in.Backup.State {
	case "ok":
		c.State, c.Fix = "ok", ""
	case "unknown", "unchecked", "":
		c.Fix = "Review who makes backups and when a restore last worked."
	default:
		c.State, c.Fix = "to_fix", "Review backups and test a restore."
	}
	return c
}

func (r *Report) addArea(id string, checks []*Check) {
	a := Area{ID: id, Name: labels[id], State: "good"}
	for _, c := range checks {
		a.Checks = append(a.Checks, *c)
		if c.CheckedAt != nil && (r.CheckedAt == nil || c.CheckedAt.After(*r.CheckedAt)) {
			r.CheckedAt = c.CheckedAt
		}
		switch c.State {
		case "to_fix":
			r.ToFix += max(1, len(c.Issues))
			a.State = "to_fix"
		case "cant_tell":
			r.Unknown++
			if c.Core && a.State != "to_fix" {
				a.State = "cant_tell"
			}
		case "ok":
			r.OK++
		}
	}
	r.Areas = append(r.Areas, a)
}

func (r Report) summary() string {
	if r.Unknown == 0 && r.ToFix == 0 {
		return fmt.Sprintf("pg_sage found nothing to fix. All %d checks ran.", r.OK)
	}
	var parts []string
	if r.ToFix == 1 {
		parts = append(parts, "1 thing to fix.")
	}
	if r.ToFix > 1 {
		parts = append(parts, fmt.Sprintf("%d things to fix.", r.ToFix))
	}
	if r.Unknown == 1 {
		parts = append(parts, "pg_sage could not check 1 thing.")
	}
	if r.Unknown > 1 {
		parts = append(parts, fmt.Sprintf("pg_sage could not check %d things.", r.Unknown))
	}
	if r.OK > 0 {
		parts = append(parts, fmt.Sprintf("%d checks passed.", r.OK))
	}
	return strings.Join(parts, " ")
}

// Only translate known producer codes. Never put raw database errors on the page.
func explainMissing(c *Check, reason string) bool {
	switch reason {
	case "access_denied":
		c.Text = "The monitoring role lacks permission to read this information."
		c.Fix = "Check the monitoring role's access and try again."
	case "incomplete":
		c.Text = "The check covered only part of the database."
	case "disabled":
		c.Text, c.Fix = "This check is off.", "Review the collection settings."
	case "unavailable":
		c.Text = "The database did not provide this information."
	case "collection_failed":
		c.Text = "The last check did not finish."
	case "not_applicable":
		c.State, c.Text, c.Fix = "not_needed", "This check does not apply here.", ""
	case "learning":
		c.Text, c.Fix = "More measurements are needed.", "Wait for another collection cycle."
	default:
		return false
	}
	return true
}
