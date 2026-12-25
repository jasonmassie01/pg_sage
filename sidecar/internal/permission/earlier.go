package permission

import "time"

// Reasons that an earlier answer of a person can give. Like every other limit
// they are applied after Decide and only ever lower its answer.
const (
	SaidNotNow Reason = "not_now"
	SaidNever  Reason = "never_here"
	YouDecided Reason = "you_decided"
	MoreUrgent Reason = "more_urgent"
)

// Answer is what a person last said about a change that did not run.
type Answer string

// Answers. BroughtBack takes back a "Not now" or a "Never".
const (
	NoAnswer    Answer = ""
	NotNow      Answer = "not_now"
	Never       Answer = "never"
	Cancelled   Answer = "cancelled"
	BroughtBack Answer = "brought_back"
)

// Earlier is that answer with what has happened since.
type Earlier struct {
	Said  Answer
	Until time.Time // end of a "Not now": 7 days, on an Act now card 1 hour
	Rose  bool      // the issue is more urgent now than when the person answered
	// Critical: since then the change became one that a critical deadline depends
	// on. Such a deadline does not wait for an answer given before anyone knew it.
	Critical bool
}

// Highest is the highest verdict that the answer leaves, with the reason; Run
// and no reason when the answer does not count. What a person has put off, refused or
// cancelled once is asked again and never started alone, also after the time of
// a "Not now" has ended.
func (e Earlier) Highest(now time.Time) (Verdict, Reason) {
	quiet := e.Said == Never || e.Said == NotNow && now.Before(e.Until)
	switch {
	case e.Said == NoAnswer || e.Critical:
		return Run, ""
	case e.Rose && (e.Said == NotNow || e.Said == Never):
		return Ask, MoreUrgent
	case quiet && e.Said == Never:
		return Tell, SaidNever
	case quiet:
		return Tell, SaidNotNow
	}
	return Ask, YouDecided
}

// earlier holds the words for these reasons; the caller fills {date} and {object}.
var earlier = map[Reason]words{
	SaidNotNow: {"You said Not now, so pg_sage asks again on {date}.",
		"Press Ask me now to decide today."},
	SaidNever:  {"You said Never for {object}.", "Press Ask me again to change that."},
	YouDecided: {"You decided about this change before, so pg_sage asks you again.", choose},
	MoreUrgent: {"This got more urgent since you answered, so pg_sage asks again.", choose},
}

// Words returns the sentence and the fix of a reason, empty for an unknown one.
func Words(r Reason) (text, fix string) {
	w, ok := dictionary[r]
	if !ok {
		w = earlier[r]
	}
	return w.text, w.fix
}
