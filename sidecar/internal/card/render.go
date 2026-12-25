package card

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pg-sage/sidecar/internal/urgency"
)

// MaxPush is the length of a one-line push, in characters.
const MaxPush = 90

// When is the urgency in words: "Act now", "Plan by 3 Jan 2027",
// "Plan this week", "Tidy up", or "" for a card without an urgency.
func When(c Card, zone *time.Location) string {
	switch c.Urgency {
	case urgency.Now:
		return "Act now"
	case urgency.Tidy:
		return "Tidy up"
	case urgency.Plan:
		if c.By != nil {
			return "Plan by " + c.By.In(zone).Format("2 Jan 2006")
		}
		return "Plan " + c.Horizon
	}
	return ""
}

// Home renders the card as Home shows it, one element per line.
func Home(c Card, zone *time.Location) string {
	lines := []string{c.Title}
	if when := When(c, zone); when != "" {
		lines[0] = when + ": " + c.Title
	}
	lines = append(lines, c.texts()...)
	if c.Names != "" {
		lines = append(lines, c.Names)
	}
	var labels []string
	for _, b := range c.Buttons {
		labels = append(labels, "["+b.Label+"]")
	}
	if len(labels) > 0 {
		lines = append(lines, strings.Join(labels, " "))
	}
	return strings.Join(lines, "\n")
}

// Push renders one line of at most MaxPush characters: database, title, and
// the instruction if it fits, else the urgency if it fits. The title is never
// cut; a very long database name is.
func Push(c Card, zone *time.Location) string {
	title := stop(c.Title)
	room := MaxPush - utf8.RuneCountInString(title) - len(": ")
	line := cut(c.Database, room) + ": " + title
	for _, more := range []string{c.Todo, stop(When(c, zone))} {
		if more != "" && utf8.RuneCountInString(line+" "+more) <= MaxPush {
			return line + " " + more
		}
	}
	return line
}

// CLI renders one line for `pg_sage status`.
func CLI(c Card, zone *time.Location) string {
	head := c.Database + "  "
	if when := When(c, zone); when != "" {
		head += when + ": "
	}
	return head + stop(c.Title) + " " + c.Todo
}

func stop(s string) string {
	if s == "" || strings.HasSuffix(s, ".") {
		return s
	}
	return s + "."
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:max(n-1, 0)]) + "…"
}
