package briefing

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/card"
)

// WeeklyHome is read through the Home and Issues projections. A failed
// projection can never turn a missing check into a quiet week.
type WeeklyHome struct {
	State, Sentence string
	Issues          []card.Card
	Total           int
	Partial         bool
}

type ReadWeeklyHome func(context.Context, string) WeeklyHome

func (w *Worker) WithWeeklyHome(pool *pgxpool.Pool, read ReadWeeklyHome) *Worker {
	w.weeklyPool = pool
	w.weeklyHome = read
	return w
}

func BuildWeekly(h WeeklyHome, week DigestInput) Digest {
	d := BuildDigest(week)
	d.Weekly = true
	d.Headline = h.Sentence
	if h.Partial || h.Sentence == "" {
		d.Gaps = append(d.Gaps, "Some open issues could not be checked.")
		d.Counts.Incomplete = true
	}
	if d.Headline == "" || (h.State == "watching" && (d.Counts.Incomplete || h.Total > 0)) {
		d.Headline = "Check the latest issues and missing checks on " + week.Database + "."
	}
	section := Section{Key: "open", Title: "Open issues", Items: []SectionItem{}}
	for _, c := range h.Issues {
		if c.Database != week.Database || c.Title == "" {
			continue
		}
		if len(section.Items) >= 5 {
			break
		}
		section.Items = append(section.Items, SectionItem{Label: c.Title, Detail: c.Todo})
	}
	if more := h.Total - len(section.Items); more > 0 {
		section.Summary = fmt.Sprintf("See %d more in Issues.", more)
	} else if len(section.Items) == 0 {
		if h.Partial || h.State != "watching" {
			section.Summary = "Check Issues for the latest status."
		} else {
			section.Summary = "None reported."
		}
	}
	d.Sections = append([]Section{section}, d.Sections...)
	d.Hash = digestHash(d)
	return d
}

func (w *Worker) generateWeekly(ctx context.Context) Result {
	w.window.Start = w.window.End.AddDate(0, 0, -7)
	view := w.weeklyHome(ctx, w.database)
	in := w.gatherDigest(ctx, w.window)
	d := BuildWeekly(view, in)
	payload := Payload{Window: w.window, Digest: &d, TotalOpen: view.Total, database: w.database}
	text := d.Text()
	id := w.storeBriefing(ctx, text, false, 0, payload)
	return Result{ID: id, Text: text, Payload: payload}
}

func weeklyKey(scope string, at time.Time) string {
	year, week := at.ISOWeek()
	return hashOf([]string{scope, fmt.Sprintf("%04d-W%02d", year, week)})
}

func (w *Worker) weeklyTime(now time.Time) time.Time {
	if w.cfg != nil && w.cfg.Alerting.Timezone != "" {
		if loc, err := time.LoadLocation(w.cfg.Alerting.Timezone); err == nil {
			return now.In(loc)
		}
	}
	return now
}

// Process claims live on the common control DB, independently of the
// database that holds each briefing's row and locally allocated row ID.
func (w *Worker) weeklyClaim(ctx context.Context, s digestSend) (bool, error) {
	db := w.weeklyPool
	if db == nil {
		db = w.pool
	}
	if db == nil {
		return false, fmt.Errorf("missing control database")
	}
	tag, err := db.Exec(ctx, claimDigestSQL, "weekly:"+s.scope, s.hash, nil)
	return tag.RowsAffected() == 1, err
}

func weeklyRollup(parts []rollupPart) string {
	var b strings.Builder
	fmt.Fprintf(&b, "pg_sage · last 7 days · %d databases\n", len(parts))
	for i, p := range parts {
		if i >= 20 {
			fmt.Fprintf(&b, "and %d more. Open pg_sage for the full list.\n", len(parts)-i)
			break
		}
		fmt.Fprintf(&b, "\n%s\n%s\n", p.database, p.digest.Text())
	}
	return b.String()
}
