package api

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/urgency"
)

type homeCards struct {
	SessionReviews []executor.LockReview `json:"session_reviews,omitempty"`
	Cards          []card.Card           `json:"cards"`
	TotalIssues    int                   `json:"total_issues"`
	Incomplete     bool                  `json:"incomplete"`
}

func readHomeIssues(r *http.Request, mgr *fleet.DatabaseManager, scope string, v *homeSnapshot) {
	ctx, cancel := context.WithTimeout(withReaderZone(r, mgr), 10*time.Second)
	defer cancel()
	report := collectCases(ctx, mgr, scope)
	enrichHome(v, report, ctx.Err() != nil)
	v.readSessionReviews(ctx, mgr, report)
}

// A registration may disappear between the inventory and case reads. Never
// surface its old details, and never turn that partial result into an all-clear.
func enrichHome(v *homeSnapshot, report casesReport, expired bool) {
	allowed := make(map[string]bool, len(v.Databases))
	for _, db := range v.Databases {
		allowed[db.Name] = true
	}
	missing := expired || len(report.Unavailable) > 0 || len(report.Truncated) > 0
	open := make([]cases.Case, 0, len(report.Cases))
	for _, c := range report.Cases {
		switch {
		case !allowed[c.DatabaseName]:
			missing = true
		case c.State == cases.StateOpen:
			open = append(open, c)
		}
	}
	top, err := issuesPage(open, url.Values{"limit": {"4"}})
	v.homeCards = &homeCards{Cards: top.Issues, TotalIssues: top.Total,
		Incomplete: missing || err != nil || top.Capped}
	switch {
	case v.State == "act_now" || v.State == "unreachable" ||
		v.State == "cant_tell" || v.State == "no_data":
		// Preserve the direct evidence. Missing checks remain explicit in incomplete.
	case len(v.Cards) > 0 && v.Cards[0].Urgency == urgency.Now:
		v.State = "act_now"
		v.Sentence = "Check urgent issues on " + v.Cards[0].Database + "."
	case v.Incomplete:
		v.State, v.Sentence = "cant_tell", "Some checks are incomplete. Review the issues we found."
	case v.State == "watching" && top.Total > 0:
		v.State = "issues"
		v.Sentence = "There are open issues on " + v.Cards[0].Database + "."
	}
}
