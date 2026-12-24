package card

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pg-sage/sidecar/internal/urgency"
)

// Limits of a card before Details.
const (
	MaxTitleWords    = 12
	MaxTitleRunes    = 70
	MaxWords         = 50
	MaxSentences     = 5 // after the title
	MaxSentenceWords = 25
	MaxGrade         = 8.0
	MaxButtons       = 3
)

// Size is what Validate measures.
type Size struct {
	TitleWords, TitleRunes            int
	Words, Sentences, LongestSentence int // Words includes the title
	Grade                             float64
}

// Measure returns the size of a card's text before Details.
func Measure(c Card) Size {
	names := c.names()
	title := withoutNames(c.Title, names)
	s := Size{TitleWords: len(wordsIn(title)), TitleRunes: utf8.RuneCountInString(c.Title)}
	s.Words, s.LongestSentence = s.TitleWords, s.TitleWords
	parts := []string{title}
	for _, text := range c.texts() {
		text = withoutNames(text, names)
		parts = append(parts, text)
		for _, one := range sentences(text) {
			n := len(wordsIn(one))
			s.Words += n
			s.Sentences++
			s.LongestSentence = max(s.LongestSentence, n)
		}
	}
	s.Grade = Grade(parts...)
	return s
}

// Validate reports everything that keeps a card from being shown. A card that
// fails is replaced by the fallback card of chapter 02, section 2.4.
func Validate(c Card) error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}
	checkSize(Measure(c), fail)
	checkFields(c, fail)
	checkUrgency(c, fail)
	checkButtons(c, fail)
	for _, b := range c.Buttons {
		checkAnswers(c, b, fail)
		checkConfirm(c, b.Confirm, fail)
	}
	checkUndo(c, fail)
	checkNames(c, fail)
	names := c.names()
	for _, text := range append([]string{c.Title}, c.texts()...) {
		if bad := Lint(text, names...); len(bad) > 0 {
			fail("banned or unexplained: %s in %q", strings.Join(bad, ", "), text)
		}
	}
	return errors.Join(errs...)
}

type failFunc func(format string, args ...any)

func checkSize(s Size, fail failFunc) {
	atMost := func(what string, got, limit int) {
		if got > limit {
			fail("%s: %d, limit %d", what, got, limit)
		}
	}
	atMost("title words", s.TitleWords, MaxTitleWords)
	atMost("title characters", s.TitleRunes, MaxTitleRunes)
	atMost("words", s.Words, MaxWords)
	atMost("sentences after the title", s.Sentences, MaxSentences)
	atMost("words in one sentence", s.LongestSentence, MaxSentenceWords)
	if s.Grade > MaxGrade {
		fail("reading grade: %.1f, limit %.1f", s.Grade, MaxGrade)
	}
}

func checkFields(c Card, fail failFunc) {
	for name, text := range map[string]string{"id": c.ID, "database": c.Database,
		"title": c.Title, "effect": c.Effect, "todo": c.Todo} {
		if strings.TrimSpace(text) == "" {
			fail("%s is empty", name)
		}
	}
	switch c.Kind {
	case Issue, Change, Incident, Setup:
	default:
		fail("kind %q is unknown", c.Kind)
	}
	switch c.Who {
	case You, PgSage, Provider, Developer:
	default:
		fail("who %q is unknown", c.Who)
	}
	if c.Todo != NothingToDo && !startsWithVerb(c.Todo) {
		fail("todo must start with a verb: %q", c.Todo)
	}
	if len(sentences(c.Sure)) > 1 {
		fail("sure is more than one sentence")
	}
	if c.Doing != "" && !strings.Contains(c.Doing, "pg_sage") {
		fail("doing is only for what pg_sage did or does: %q", c.Doing)
	}
}

// checkUrgency: an issue has an urgency, a plan has a date or a horizon, an
// incident is Act now. A change or a setup note may have none.
func checkUrgency(c Card, fail failFunc) {
	switch c.Urgency {
	case urgency.Now, urgency.Plan, urgency.Tidy:
	case urgency.None:
		if c.Kind == Issue {
			fail("an issue needs an urgency")
		}
	default:
		fail("urgency %q is unknown", c.Urgency)
	}
	if c.Kind == Incident && c.Urgency != urgency.Now {
		fail("an incident is always Act now")
	}
	if c.Urgency == urgency.Plan && c.By == nil && c.Horizon == "" {
		fail("a plan needs a date or a horizon")
	}
	if c.By != nil && c.Horizon != "" {
		fail("a horizon is only used when there is no date")
	}
}

func checkButtons(c Card, fail failFunc) {
	if len(c.Buttons) > MaxButtons {
		fail("%d buttons, limit %d", len(c.Buttons), MaxButtons)
	}
	seen := map[string]bool{}
	for _, b := range c.Buttons {
		if strings.TrimSpace(b.Label) == "" || seen[b.Label] {
			fail("button label %q is empty or used twice", b.Label)
		}
		seen[b.Label] = true
		if !operations[b.Do] {
			fail("button %q does nothing known: %q", b.Label, b.Do)
		}
		if bad := Lint(b.Label, c.names()...); len(bad) > 0 {
			fail("banned in button %q: %s", b.Label, strings.Join(bad, ", "))
		}
	}
	if _, label, ok := strings.Cut(strings.ToLower(c.Todo), "press "); ok && !c.hasButton(label) {
		fail("the todo names a button that is not there: %q", c.Todo)
	}
}

// checkAnswers: "Never" is no answer to an outage. While a session that holds
// others up can be ended, "Not now" is none either.
func checkAnswers(c Card, b Button, fail failFunc) {
	switch {
	case b.Do == "never" && c.Urgency == urgency.Now:
		fail("a card that says Act now does not offer %q", b.Label)
	case b.Do == "later" && c.Kind == Incident && c.does("end_session"):
		fail("a pile-up that can be ended does not offer %q", b.Label)
	}
}

// Beginnings of the undo sentence. A reason may follow. A change of the first
// kind says what undo does ("Undo builds it again.") or that there is nothing
// to undo.
const (
	isFinal     = "This cannot be undone"
	byDeveloper = "pg_sage cannot undo this" // work that a developer does
	// pg_sage refuses the reverse, and the person can do it: "pg_sage will not
	// turn it off again, but you can: the command is in Details."
	notByPgSage = "pg_sage will not "
	butYouCan   = ", but you can"
)

// checkUndo: a card that offers a change says what undo does or that there is
// none. A change that cannot be undone has a button that names it and asks once
// more.
func checkUndo(c Card, fail failFunc) {
	if strings.HasPrefix(c.Undo, byDeveloper) && c.Who != Developer {
		fail("%q is only for work of a developer", c.Undo)
	}
	lost := strings.HasPrefix(c.Undo, isFinal)
	final := lost || strings.HasPrefix(c.Undo, notByPgSage) && strings.Contains(c.Undo, butYouCan)
	undoable := strings.HasPrefix(c.Undo, "Undo ") || strings.Contains(c.Undo, "nothing to undo")
	for _, b := range c.Buttons {
		switch {
		case b.Do != "approve" && b.Do != "end_session":
		case !final && !undoable:
			fail("a card that offers a change must say if it can be undone: %q", c.Undo)
		case b.Do == "end_session" && !lost:
			fail("ending a session cannot be undone, and the card must say so")
		case final && b.Label == DoIt:
			fail("a change that pg_sage cannot undo needs a button that names it")
		case final && b.Confirm == nil:
			fail("pg_sage cannot undo %q, so it must ask once more", b.Label)
		case !final && b.Label != DoIt:
			fail("the button of a change that can be undone is %q, not %q", DoIt, b.Label)
		}
	}
}

// indexRE finds an index that a statement builds or removes, as Fill writes it.
var indexRE = regexp.MustCompile(`(?:CREATE (?:UNIQUE )?|DROP |REINDEX )INDEX (?:CONCURRENTLY )?` +
	`(?:"(?:[^"]|"")*"\.)?"((?:[^"]|"")*)"`)

// checkNames: whoever says yes to a change of an index has read its full name.
func checkNames(c Card, fail failFunc) {
	if !c.does("approve") {
		return
	}
	for _, sql := range c.Details.SQL {
		for _, m := range indexRE.FindAllStringSubmatch(sql, -1) {
			name := plain("", strings.ReplaceAll(m[1], `""`, `"`))
			if replaceWord(c.Names, name, "") == c.Names {
				fail("the change touches the index %q, and the card does not name it", name)
			}
		}
	}
}

func checkConfirm(c Card, q *Confirm, fail failFunc) {
	if q == nil {
		return
	}
	if strings.TrimSpace(q.Title) == "" || len(q.Lines) == 0 {
		fail("the second question needs a title and a line")
	}
	if strings.TrimSpace(q.Yes) == "" || strings.TrimSpace(q.No) == "" || q.Yes == q.No {
		fail("the second question needs two different answers: %q, %q", q.Yes, q.No)
	}
	if n := utf8.RuneCountInString(q.Title); n > MaxTitleRunes {
		fail("the second question has %d characters, limit %d", n, MaxTitleRunes)
	}
	for _, text := range append([]string{q.Title, q.Yes, q.No}, q.Lines...) {
		if bad := Lint(text, c.names()...); len(bad) > 0 {
			fail("banned in the second question: %s in %q", strings.Join(bad, ", "), text)
		}
		for _, one := range sentences(withoutNames(text, c.names())) {
			if n := len(wordsIn(one)); n > MaxSentenceWords {
				fail("words in one sentence of the second question: %d", n)
			}
		}
	}
}

// does reports whether a button of the card starts the operation.
func (c Card) does(operation string) bool {
	return slices.ContainsFunc(c.Buttons, func(b Button) bool { return b.Do == operation })
}

// hasButton reports whether text, in lower case, starts with the label of a button.
func (c Card) hasButton(text string) bool {
	return slices.ContainsFunc(c.Buttons, func(b Button) bool {
		return strings.HasPrefix(text, strings.ToLower(b.Label))
	})
}

// verbs that may start a Todo. A new one is added here on purpose.
var verbs = map[string]bool{
	"add": true, "ask": true, "check": true, "choose": true, "close": true, "copy": true,
	"end": true, "fix": true, "free": true, "give": true, "look": true, "make": true,
	"move": true, "pick": true, "press": true, "restart": true, "run": true, "start": true,
	"stop": true, "tell": true, "turn": true, "upgrade": true, "wait": true,
}

func startsWithVerb(todo string) bool {
	first, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(todo)), " ")
	return verbs[first]
}
