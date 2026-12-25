package notify

import (
	"fmt"
	"slices"
	"strings"
)

// GroupReach retains full membership in the private event. Each outbound
// route derives its own body and structured data again at delivery time.
func GroupReach(e Event, host string, names []string) Event {
	e.DedupKey = "many_unreachable:" + host
	return describeReach(e, names)
}

func ReachNames(e Event) []string {
	switch raw := e.Data["reach_names"].(type) {
	case []string:
		return slices.Clone(raw)
	case []any:
		out := make([]string, 0, len(raw))
		for _, v := range raw {
			name, ok := v.(string)
			if !ok || name == "" || name == "all" {
				return nil
			}
			out = append(out, name)
		}
		return out
	}
	return nil
}

func describeReach(e Event, names []string) Event {
	label := fmt.Sprintf("%d databases", len(names))
	database := "all"
	if len(names) == 1 {
		database = names[0]
		label = database
	}
	e.Subject = "pg_sage cannot reach " + label + "."
	e.Body = "Check that the database server is running. Affected databases include " +
		strings.Join(names, ", ") + "."
	if e.Resolve {
		e.Subject = "pg_sage can reach " + label + " again."
		e.Body = "Contact has been restored for " + strings.Join(names, ", ") + "."
	}
	e.Data = map[string]any{"database": database, "signal": "database_unreachable",
		"cause": e.Data["cause"], "since": e.Data["since"], "reach_names": slices.Clone(names)}
	return e
}

func scopedReach(ch Channel, e Event) (Event, bool) {
	var allowed []string
	for _, db := range ReachNames(e) {
		if len(ch.Databases) == 0 || slices.Contains(ch.Databases, db) {
			allowed = append(allowed, db)
		}
	}
	if len(allowed) == 0 {
		return Event{}, false
	}
	return describeReach(e, allowed), true
}
