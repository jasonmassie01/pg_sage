package api

import (
	"context"
	"net/url"
	"time"

	"github.com/pg-sage/sidecar/internal/briefing"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// WeeklyHome uses exactly the read models a person would see for this
// database. Never fall back to an unscoped summary for a missing runtime.
func WeeklyHome(ctx context.Context, mgr *fleet.DatabaseManager, db string) briefing.WeeklyHome {
	out := briefing.WeeklyHome{Partial: true}
	if mgr == nil || db == "" || db == "all" || mgr.GetInstance(db) == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	home := homeOverview(mgr.FleetStatus().Databases, db)
	if len(home.Databases) != 1 {
		return out
	}
	out.State, out.Sentence = home.State, home.Sentence
	report := collectCases(ctx, mgr, db)
	page, err := issuesPage(report.Cases, url.Values{"limit": {"5"}})
	if err != nil {
		return out
	}
	out.Total, out.Issues = page.Total, page.Issues
	out.Partial = page.Capped || len(report.Unavailable) > 0 || len(report.Truncated) > 0 ||
		ctx.Err() != nil
	return out
}
