package api

import (
	"maps"
	"slices"
	"strings"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/findingcat"
	"github.com/pg-sage/sidecar/internal/signalid"
)

func issueParts(c cases.Case) (category, object string, detail map[string]any) {
	if len(c.Evidence) != 0 {
		detail = c.Evidence[0].Detail
	}
	signals, _ := detail["signal_ids"].([]string)
	queued, _ := detail["lock_queue_escalated"].(bool)
	lock := c.SourceType == cases.SourceIncidentType &&
		slices.Contains(signals, signalid.LockContention)
	chain := strings.HasPrefix(c.ID, "finding:"+c.DatabaseName+":lock_chain:lock:")
	n := int64Value(detail["total_blocked"])
	if c.State == cases.StateOpen && (lock || queued || chain && n > 0) {
		detail = maps.Clone(detail)
		detail["urgency"] = "now"
		if chain && n > 0 {
			detail["total_blocked"] = n
		}
		return "sessions_blocked", "", detail
	}
	// Database names may contain ':'.
	if tail, ok := strings.CutPrefix(c.ID, "finding:"+c.DatabaseName+":"); ok {
		if category, object, ok := splitIssueID(tail); ok {
			return category, object, detail
		}
	}
	return string(c.SourceType), "", detail
}

// splitIssueID reads "category:type:object[:rule]". The name of a rule family
// ("agent_posture:AP-03") holds a ":" of its own, and its rule is repeated at
// the end.
func splitIssueID(tail string) (category, object string, ok bool) {
	category, rest, ok := strings.Cut(tail, ":")
	if !ok {
		return "", "", false
	}
	rule := ""
	if family, known := findingcat.Lookup(category + ":"); known && family.Prefix {
		if rule, rest, ok = strings.Cut(rest, ":"); !ok {
			return "", "", false
		}
		category += ":" + rule
	}
	_, object, ok = strings.Cut(rest, ":")
	if rule != "" {
		object = strings.TrimSuffix(object, ":"+rule)
	}
	return category, object, ok
}

func issueCard(c cases.Case) card.Card {
	category, object, detail := issueParts(c)
	return card.FromFact(card.Fact{ID: c.ID, DatabaseName: c.DatabaseName,
		Title: c.Title, Severity: string(c.Severity), Category: category, Object: object,
		Detail: detail, LimitReached: c.Urgency.LimitReached})
}
