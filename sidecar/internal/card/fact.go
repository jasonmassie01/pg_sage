package card

import (
	"math"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/pg-sage/sidecar/internal/urgency"
	"github.com/pg-sage/sidecar/internal/words"
)

// FindingID keeps the notification link and the projected case identical.
func FindingID(database, category, objectType, object, rule string) string {
	parts := []string{"finding", database, category, objectType, object}
	if rule != "" {
		parts = append(parts, rule)
	}
	return strings.Join(parts, ":")
}

type Fact struct {
	ID, DatabaseName, Title, Category, Object, Severity string
	Detail                                              map[string]any
	LimitReached                                        bool
}

func textField(value any) string { v, _ := value.(string); return v }

// Issue cards are read-only. Only the existing approval endpoint may issue
// executable SQL and buttons tied to the user's actual rights and revision.
var issueCopies = sync.OnceValue(func() map[string]Entry {
	all, err := Catalogue()
	if err != nil {
		panic(err) // Embedded data, never database content.
	}
	result := make(map[string]Entry, len(all))
	for _, item := range all {
		result[item.Issue] = item
	}
	return result
})

func FromFact(c Fact) Card {
	category, object, detail := c.Category, c.Object, c.Detail
	level := Priority(c.Severity, c.LimitReached, detail)
	q := url.Values{"database": {c.DatabaseName}, "case": {c.ID}}
	out := Card{
		ID: c.ID, Database: c.DatabaseName, Object: readableObject(issueLine(object)),
		Kind: Issue, Urgency: level, Who: You,
		Title: "An issue needs a closer look", Effect: "Check what changed on this database.",
		Todo:    "Look at the evidence before making a change.",
		Buttons: []Button{{Label: "Show details", Do: "open", Href: "#/issues?" + q.Encode()}},
	}
	if level == urgency.Plan {
		out.Horizon = urgency.ThisWeek
		if due, err := time.Parse(time.RFC3339, textField(detail["due_at"])); err == nil {
			out.By, out.Horizon = &due, ""
		} else if detail["horizon"] == urgency.ThisMonth {
			out.Horizon = urgency.ThisMonth
		}
	}
	if level == urgency.None {
		out.Kind = Setup
	}
	display := out
	display.Title = issueLine(c.Title)
	display.Effect = "The evidence shows what pg_sage saw on this database."
	plainCopy(&display, category, detail)
	issueCopy(&display, category, detail)
	if Validate(display) == nil {
		return display
	}
	if found := named(out); Validate(found) == nil {
		return found
	}
	return out
}

func issueLine(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text))
}

func Priority(severity string, limitReached bool, detail map[string]any) urgency.Urgency {
	if limitReached {
		return urgency.Now
	}
	switch textField(detail["urgency"]) {
	case "now":
		return urgency.Now
	case "plan":
		return urgency.Plan
	case "tidy":
		return urgency.Tidy
	case "note":
		return urgency.None
	}
	switch severity {
	case "critical":
		return urgency.Now
	case "warning":
		return urgency.Plan
	default:
		return urgency.Tidy
	}
}

// Only use a catalogue sentence if the recorded evidence supports it.
// Never derive names from SQL or use sample values for missing evidence.
func issueCopy(out *Card, category string, detail map[string]any) {
	if category == "sessions_blocked" {
		out.Title = "Some sessions are blocked"
		if n, ok := detail["total_blocked"].(int64); ok && n > 0 {
			out.Title = words.CountOf(n, "session is blocked", "sessions are blocked")
		}
		out.Effect = "People may have to wait for the app to respond."
		out.Todo = "Check which session holds the lock."
		return
	}
	if category == "query_regression" {
		observedRegression(out, detail)
		return
	}
	if category == "sequence_exhaustion" {
		observedCounter(out, detail)
		return
	}
	values := map[string]string{"database": out.Database}
	for _, name := range []string{"table", "parent", "index", "replica", "job", "duration",
		"size", "calls", "rows", "version", "times", "before", "after", "last", "limit"} {
		if v, ok := detail[name].(string); ok {
			values[name] = v
		}
	}
	if values["table"] == "" {
		values["table"], _ = detail["table_name"].(string)
	}
	kind := specificCopy(category, detail, values)
	entry, ok := issueCopies()[kind]
	if !ok {
		return
	}
	t := entry.Card
	partial := Card{Title: t.Title, Effect: t.Effect, Names: t.Names}
	filled, err := Fill(partial, values, nil)
	if err == nil {
		out.Title, out.Effect, out.Names = filled.Title, filled.Effect, filled.Names
		// Blind spots can be inferred from the check itself. A claimed gain or
		// an exact match between two indexes would require additional proof.
		if kind == "no_known_backup" || kind == "unused_index" {
			_, out.Sure = entry.SureRow(values)
		}
	}
}

// A sequence name is not necessarily its owning table. The caller already
// exposes the qualified object separately, including non-table sequences.
func observedCounter(out *Card, d map[string]any) {
	out.Title = "An ID counter is running out of numbers"
	out.Effect = "At the limit, new rows may fail to save."
	out.Todo = "Check how soon the numbers could run out."
	if pct, ok := d["usage_pct"].(float64); ok && pct >= 0 && pct <= 100 {
		out.Sure = words.Percent(pct) + " of the numbers are used."
	}
}

// Compare the observed interval to its measured baseline. Do not infer the
// query text, a table, a date range or a cause from a slowdown alone.
func observedRegression(out *Card, d map[string]any) {
	before, _ := d["baseline_ms"].(float64)
	after, _ := d["interval_mean_ms"].(float64)
	if before <= 0 || after <= before || math.IsNaN(after) || math.IsNaN(before) {
		return
	}
	label := words.Slower((after - before) / before * 100)
	if label == "" {
		return
	}
	out.Title = "A query is " + label
	out.Effect = "Pages that use it may take longer to load."
	out.Todo = "Check what changed before the slow period."
}

func specificCopy(category string, d map[string]any, values map[string]string) string {
	switch category {
	case "duplicate_index":
		values["index"], _ = d["drop_index"].(string)
		values["keep"], _ = d["keep_index"].(string)
		if values["index"] != "" && values["keep"] != "" &&
			values["index"] != values["keep"] {
			return "duplicate_index"
		}
	case "missing_fk_index":
		return "unindexed_foreign_key"
	case "stale_statistics":
		return "missing_statistics"
	case "invalid_index":
		return "broken_index"
	case "unused_index":
		return "unused_index"
	case "forecast_disk_growth", "managed_storage_runway":
		return "disk_almost_full"
	case "recoverability_unknown":
		return "no_known_backup"
	case "restore_drill_failed":
		return "test_restore_failed"
	case "replication_lag", "subscription_lag":
		return "copy_behind"
	}
	return ""
}
