package card

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// banned lists the words of chapter 02 that must not appear before
// Details. A plural or a possessive counts as the same word.
var banned = []string{
	// Names for a problem or a fix.
	"finding", "case", "signal", "condition", "recommendation", "candidate", "proposal",
	"action", "request", "queue item",
	// Names for what pg_sage may do.
	"trust level", "execution mode", "autonomy level", "class", "tier", "ramp",
	"promotion", "demerit", "handoff", "severity", "risk tier",
	// Names for undo and results.
	"rollback", "inverse", "forward fix", "verdict", "outcome", "verification",
	"ledger", "value", "posture", "recoverability", "restore drill", "sidecar",
	// Old page names.
	"inbox", "review", "fleet",
	// Terms of the trade.
	"custodian", "parked", "withheld", "envelope", "blast radius", "bloat", "sequence",
	"multixact", "wraparound", "wal", "checkpoint", "hypopg", "relation", "operator class",
	"collation", "predicate", "guc", "pid",
}

var (
	bannedRE = compileBanned()
	codeRE   = regexp.MustCompile(`\b(?:AP-\d+|D\d+|L\d+|G-M\d+|[A-Z]{2,}-\d+)\b`)
	snakeRE  = regexp.MustCompile(`[A-Za-z0-9]+(?:_[A-Za-z0-9…]+)+…?`)
	keyRE    = regexp.MustCompile(`\b[a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)+\b`)
	fieldRE  = regexp.MustCompile(`\{[^}]*\}`)
)

func compileBanned() *regexp.Regexp {
	words := append([]string(nil), banned...)
	sort.Slice(words, func(i, j int) bool { return len(words[i]) > len(words[j]) })
	for i, w := range words {
		w = strings.ReplaceAll(regexp.QuoteMeta(w), " ", `\s+`)
		if stem, ok := strings.CutSuffix(w, "y"); ok {
			w = stem + "(?:y|ie)" // severity, severities
		}
		words[i] = w
	}
	return regexp.MustCompile(`(?i)\b(` + strings.Join(words, "|") + `)(?:e?s)?\b`)
}

// Lint returns every word in text that a person should not have to read.
// names are the owner's own words: the database and the parts of the object.
// They are allowed, even when they contain an underscore or a banned word.
func Lint(text string, names ...string) []string {
	text = withoutNames(text, names)
	var out []string
	out = append(out, bannedRE.FindAllString(text, -1)...)
	out = append(out, codeRE.FindAllString(text, -1)...)
	out = append(out, fieldRE.FindAllString(text, -1)...)
	for _, w := range snakeRE.FindAllString(text, -1) {
		if w != "pg_sage" {
			out = append(out, w)
		}
	}
	for _, w := range keyRE.FindAllString(text, -1) {
		if !strings.Contains(w, "_") {
			out = append(out, w)
		}
	}
	return out
}

// nameMark stands for one of the owner's names while text is measured.
const nameMark = "Name"

func withoutNames(text string, names []string) string {
	sorted := append([]string(nil), names...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	for _, n := range sorted {
		if n != "" {
			text = replaceWord(text, n, nameMark)
		}
	}
	return text
}

// replaceWord replaces name where it stands alone, not inside another word.
func replaceWord(text, name, with string) string {
	var b strings.Builder
	for {
		i := strings.Index(text, name)
		if i < 0 {
			b.WriteString(text)
			return b.String()
		}
		end := i + len(name)
		b.WriteString(text[:i])
		if wordAt(text[:i], true) || wordAt(text[end:], false) {
			b.WriteString(name)
		} else {
			b.WriteString(with)
		}
		text = text[end:]
	}
}

func wordAt(s string, last bool) bool {
	r := []rune(s)
	if len(r) == 0 {
		return false
	}
	c := r[0]
	if last {
		c = r[len(r)-1]
	}
	return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c)
}

// names returns the owner's own words that this card may use.
func (c Card) names() []string {
	out := []string{c.Database, Short(c.Database), c.Object, Short(withoutPublic(c.Object)),
		Short(withoutPublic(tableOf(c.Object)))}
	for _, object := range strings.Split(c.Object, ",") {
		for _, part := range strings.Split(strings.TrimSpace(object), ".") {
			out = append(out, part, Short(part))
		}
	}
	return out
}

// maxName is the longest name shown in a title: the title with two names has 28
// characters of its own and must fit in 70. Postgres allows 63.
const maxName = 20

// Short cuts a long name for a title. The full name stays in Details.
func Short(name string) string {
	r := []rune(name)
	if len(r) <= maxName {
		return name
	}
	return string(r[:maxName-1]) + "…"
}
