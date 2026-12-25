package card

import (
	"bytes"
	_ "embed" // copy.json
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

//go:embed copy.json
var catalogueJSON []byte

// Entry is one issue in the catalogue: a card with {placeholders}, the finding
// categories of 2.7.0 that can lead to it, and realistic sample values.
type Entry struct {
	Issue      string   `json:"issue"`
	Categories []string `json:"categories"` // empty: 2.7.0 has none
	// Checking is the Doing while the change of this card is checked, if it is
	// not the constant Checking.
	Checking string `json:"checking,omitempty"`
	// Known says how sure pg_sage is that the problem is real or the fix helps.
	// Only the issue page shows it. Sure is often something else: a size, a risk.
	Known  string            `json:"known,omitempty"`
	Card   Card              `json:"card"`
	Sample map[string]string `json:"sample"`
}

// Catalogue returns the texts of copy.json, in file order.
func Catalogue() ([]Entry, error) {
	dec := json.NewDecoder(bytes.NewReader(catalogueJSON))
	dec.DisallowUnknownFields()
	var out []Entry
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("read copy.json: %w", err)
	}
	return out, nil
}

// Fill puts values into the placeholders of a catalogue card. by is a real
// deadline, or nil; with a deadline the horizon is dropped. Long names are cut
// in the title only. A count comes with its unit ("1 minute", "5 sessions"), so
// that one is never "1 minutes". A placeholder without a value is an error.
func Fill(template Card, values map[string]string, by *time.Time) (Card, error) {
	c := template
	var missing []string
	put := func(s string, form func(key, value string) string) string {
		return fieldRE.ReplaceAllStringFunc(s, func(m string) string {
			key := strings.Trim(m, "{}")
			v := form(key, values[key])
			if strings.TrimSpace(values[key]) == "" || strings.TrimSpace(v) == "" {
				missing = append(missing, m)
			}
			return v
		})
	}
	for _, f := range []*string{&c.ID, &c.Database, &c.Effect, &c.Doing, &c.Todo, &c.Sure,
		&c.Undo, &c.Names, &c.Object} {
		*f = put(*f, plain)
	}
	c.Title = put(c.Title, short)
	c.Buttons = append([]Button(nil), c.Buttons...)
	for i := range c.Buttons {
		c.Buttons[i].Label = put(c.Buttons[i].Label, short)
		c.Buttons[i].Confirm = fillConfirm(c.Buttons[i].Confirm, put)
	}
	c.Details = fillDetails(c.Details, put)
	if by != nil {
		c.By, c.Horizon = by, ""
	}
	if len(missing) > 0 {
		return Card{}, fmt.Errorf("card %s: no value for %s", template.ID,
			strings.Join(missing, ", "))
	}
	return c, nil
}

// SureRow is the line of the issue page about certainty: "How sure" with Known,
// else "Good to know" with Sure of the card. A text that lacks a value is left
// out. Both results are empty when nothing is left to say.
func (e Entry) SureRow(values map[string]string) (label, text string) {
	if text := fillLine(e.Known, values); text != "" {
		return "How sure", text
	}
	if text := fillLine(e.Card.Sure, values); text != "" {
		return "Good to know", text
	}
	return "", ""
}

func fillLine(text string, values map[string]string) string {
	c, err := Fill(Card{Sure: text}, values, nil)
	if err != nil {
		return ""
	}
	return c.Sure
}

type putFunc func(text string, form func(key, value string) string) string

func fillConfirm(q *Confirm, put putFunc) *Confirm {
	if q == nil {
		return nil
	}
	out := Confirm{Title: put(q.Title, short), Yes: put(q.Yes, short), No: put(q.No, short)}
	for _, line := range q.Lines {
		out.Lines = append(out.Lines, put(line, plain))
	}
	return &out
}

func fillDetails(d Details, put putFunc) Details {
	fill := func(in []string, form func(key, value string) string) []string {
		var out []string
		for _, s := range in {
			out = append(out, put(s, form))
		}
		return out
	}
	out := Details{SQL: fill(d.SQL, inSQL), Evidence: fill(d.Evidence, plain),
		IDs: fill(d.IDs, plain), Timings: fill(d.Timings, plain),
		NotChecked: fill(d.NotChecked, plain)}
	for i, line := range out.SQL {
		if strings.HasPrefix(line, "--") {
			out.SQL[i] = plain("", line) // a name must not end the comment
		}
	}
	return out
}

// plain keeps a value on one line: Postgres allows line breaks and invisible
// characters in names, and a program chooses its own application name.
func plain(_, value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, value)
}

func short(key, value string) string { return Short(plain(key, value)) }

// inSQL quotes a value as a name, always: "order" is a legal table name, and it
// only works in quotes. A process number has to be one.
func inSQL(key, value string) string {
	switch {
	case key == "pid":
		if _, err := strconv.ParseUint(value, 10, 31); err != nil {
			return ""
		}
		return value
	case key == "role" && value == "PUBLIC":
		return value
	case key == "column":
		columns := strings.Split(value, ",")
		for i, c := range columns {
			columns[i] = quote(strings.TrimSpace(c))
		}
		return strings.Join(columns, ", ")
	}
	return quote(value)
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
