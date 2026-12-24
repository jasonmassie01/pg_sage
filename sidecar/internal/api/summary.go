package api

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/urgency"
)

func InitialChannels(mgr *fleet.DatabaseManager) notify.SnapshotFunc {
	return func(ctx context.Context, names []string) notify.InitialStatus {
		v := notify.InitialStatus{}
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		home := homeOverview(mgr.FleetStatus().Databases, "all")
		seen := map[string]bool{}
		for _, row := range home.Databases {
			if len(names) > 0 && !slices.Contains(names, row.Name) {
				continue
			}
			v.Databases = append(v.Databases, row.Name)
			if ctx.Err() != nil || row.State == "unreachable" || row.State == "cant_tell" {
				v.Partial = true
				continue
			}
			report := collectCases(ctx, mgr, row.Name)
			if len(report.Truncated) > 0 || len(report.Unavailable) > 0 {
				v.Partial = true
			}
			before := len(v.Open)
			for _, c := range report.Cases {
				if c.DatabaseName != row.Name {
					v.Partial = true
					continue
				}
				e, ok := summaryAlert(c)
				if ok && !seen[e.DedupKey] {
					v.Open = append(v.Open, e)
					seen[e.DedupKey] = true
				}
			}
			if len(v.Open)-before < row.Count {
				v.Partial = true
			}
		}
		v.Partial = v.Partial || len(v.Databases) == 0 || len(names) > len(v.Databases) || ctx.Err() != nil
		return v
	}
}

func summaryAlert(c cases.Case) (notify.Event, bool) {
	if c.State != cases.StateOpen {
		return notify.Event{}, false
	}
	view := issueCard(c)
	if view.Urgency != urgency.Now {
		return notify.Event{}, false
	}
	var evt notify.Event
	switch {
	case c.SourceType == cases.SourceIncidentType && len(c.SourceIDs) > 0 && c.SourceIDs[0] != "":
		evt = notify.IncidentDetectedEvent(notify.IncidentInfo{
			ID: c.SourceIDs[0], Database: c.DatabaseName, Severity: "critical", RootCause: view.Title})
	case strings.HasPrefix(c.ID, "finding:"+c.DatabaseName+":"):
		category, obj, _ := issueParts(c)
		evt = notify.FindingOpenedEvent(view.Title, view.Effect, c.DatabaseName, category, obj, "critical")
	default:
		return notify.Event{}, false
	}
	evt.Card = &view
	return evt, true
}
