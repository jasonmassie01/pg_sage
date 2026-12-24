// Package card holds the one message object, its rules, its renderers and the
// catalogue of texts (chapter 02).
package card

import (
	"time"

	"github.com/pg-sage/sidecar/internal/urgency"
)

// Card kinds.
const (
	Issue    = "issue"
	Change   = "change"
	Incident = "incident"
	Setup    = "setup"
)

// Who has to do the Todo.
const (
	You       = "you"
	PgSage    = "pg_sage"
	Provider  = "provider"
	Developer = "developer"
)

// Fixed texts.
const (
	// NothingToDo is the one Todo that does not start with a verb.
	NothingToDo = "You don't need to do anything."
	// Checking is the Doing of a change that ran and has no result yet.
	Checking = "pg_sage checks for up to 3 days that it helps."
	// CheckingRemoval is the same after the removal of an index, which has to
	// harm nothing.
	CheckingRemoval = "pg_sage watches for 7 days that nothing misses it."
	// DoIt is the main button of a change that can be undone. A change that
	// cannot be undone has a button that names it: "End that session".
	DoIt = "Do it"
)

// Card is one message, written once on the server and shown everywhere.
type Card struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"`
	Database string          `json:"database"`
	Urgency  urgency.Urgency `json:"urgency"`
	By       *time.Time      `json:"by,omitempty"`
	Horizon  string          `json:"horizon,omitempty"`
	Title    string          `json:"title"`
	Effect   string          `json:"effect"`
	Doing    string          `json:"doing,omitempty"`
	Todo     string          `json:"todo"`
	Who      string          `json:"who"`
	Sure     string          `json:"sure,omitempty"`
	Undo     string          `json:"undo,omitempty"`
	Buttons  []Button        `json:"buttons"`
	Object   string          `json:"object,omitempty"`
	// Names is one small line above the buttons with the full name of each index
	// that the change adds, removes or keeps. It does not count towards the words.
	Names   string  `json:"names,omitempty"`
	Details Details `json:"details"`
}

// Button is a label and the operation behind it. Href is where "open" leads,
// Value what "answer" sends; the server fills them in.
type Button struct {
	Label   string   `json:"label"`
	Do      string   `json:"do"`
	Href    string   `json:"href,omitempty"`
	Value   string   `json:"value,omitempty"`
	Confirm *Confirm `json:"confirm,omitempty"`
}

// Confirm is the second question before a change that cannot be undone. No is
// the safe answer: it has the focus, and closing the question means No.
type Confirm struct {
	Title string   `json:"title"`
	Lines []string `json:"lines"`
	Yes   string   `json:"yes"`
	No    string   `json:"no"`
}

// Operations a button may start.
var operations = map[string]bool{
	"approve": true, "later": true, "never": true, "undo": true, "copy": true,
	"open": true, "answer": true, "recheck": true, "retry": true, "end_session": true,
	"cancel": true, "bring_back": true, "decline": true,
}

// NotNow is how long "Not now" keeps a card quiet, on every surface.
func NotNow(u urgency.Urgency) time.Duration {
	if u == urgency.Now {
		return time.Hour
	}
	return 7 * 24 * time.Hour
}

// Details is everything behind the fold. None of the word rules apply here.
type Details struct {
	SQL        []string `json:"sql,omitempty"`
	Evidence   []string `json:"evidence,omitempty"`
	IDs        []string `json:"ids,omitempty"`
	Timings    []string `json:"timings,omitempty"`
	NotChecked []string `json:"not_checked,omitempty"`
}

// texts returns the sentences of a card after its title, in reading order.
func (c Card) texts() []string {
	var out []string
	for _, s := range []string{c.Effect, c.Doing, c.Todo, c.Sure, c.Undo} {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
