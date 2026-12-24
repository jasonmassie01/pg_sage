package value

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/change"
)

// Each applied action counts once. Its current result can change after
// observation or undo. A grant, refusal or approval alone does not count.
type ChangeCount struct {
	Done      int64 `json:"done"`
	Helped    int64 `json:"helped"`
	Neutral   int64 `json:"no_clear_effect"`
	Undone    int64 `json:"undone"`
	Person    int64 `json:"by_person"`
	Automatic int64 `json:"by_pg_sage"`
}

type ChangePeriods struct {
	Total ChangeCount `json:"total"`
	Month ChangeCount `json:"this_month"`
	Week  ChangeCount `json:"this_week"`
}

func (c *ChangeCount) merge(other ChangeCount) {
	c.Done += other.Done
	c.Helped += other.Helped
	c.Neutral += other.Neutral
	c.Undone += other.Undone
	c.Person += other.Person
	c.Automatic += other.Automatic
}

func (c *ChangePeriods) add(outcome, verdict string, human, month, week bool, n int64) {
	info := change.FromAction(outcome, verdict)
	if info.Run != "done" || outcome == "pending" || n <= 0 {
		return
	}
	part := ChangeCount{Done: n}
	if human {
		part.Person = n
	} else {
		part.Automatic = n
	}
	switch info.Result {
	case "helped":
		part.Helped = n
	case "no_clear_effect":
		part.Neutral = n
	case "undone":
		part.Undone = n
	}
	c.Total.merge(part)
	if month {
		c.Month.merge(part)
	}
	if week {
		c.Week.merge(part)
	}
}

// The two partial covering indexes omit failures and pending verdicts.
// FromAction only inspects the verdict of a success. Only improved and
// neutral affect these counters. Keep an action even if it has no verdict.
const changeSummary = `/* pg_sage */ SELECT a.outcome, COALESCE(o.verdict,''),
 COALESCE(a.approved_by > 0,false), a.executed_at >= $1, a.executed_at >= $2, count(*)
 FROM (`

const countedActions = `SELECT id, executed_at, outcome, approved_by
 FROM sage.action_log WHERE outcome <> 'failed' AND outcome NOT IN ('pending','partial')`

const countedVerdicts = `SELECT action_log_id, verdict FROM sage.action_outcome
 WHERE verdict <> 'pending' AND verdict IN ('improved','neutral')`

const changeGroups = `) o ON o.action_log_id=a.id AND a.outcome='success'
 GROUP BY 1,2,3,4,5`

// Full history needs every eligible row, including late revisions and
// rollbacks. Read both covering indexes in their key order without
// misestimating an unbounded prepared statement as a narrow date range.
const allChangesSQL = changeSummary + countedActions + `
 AND executed_at < 'infinity'::timestamptz ORDER BY executed_at, id
 ) a LEFT JOIN (` + countedVerdicts + ` ORDER BY action_log_id` + changeGroups

// For a time window the executed_at index and individual outcome lookups
// may be much cheaper. Leave both subqueries free to flatten into one join.
const windowChangesSQL = changeSummary + countedActions + `
 AND executed_at >= COALESCE($3::timestamptz,'-infinity')
 AND executed_at < COALESCE($4::timestamptz,'infinity')
 ) a LEFT JOIN (` + countedVerdicts + changeGroups

func changeRows(ctx context.Context, q querier, f Filter, month, week time.Time) (pgx.Rows, error) {
	if f.Since.IsZero() && f.Until.IsZero() {
		return q.Query(ctx, allChangesSQL, month, week)
	}
	return q.Query(ctx, windowChangesSQL, month, week, nullableTime(f.Since), nullableTime(f.Until))
}

// Group on the server. Do not transfer a list of statements or identities
// across databases to count them. Period boundaries are UTC, [since,until).
func readChanges(ctx context.Context, q querier, f Filter) (*ChangePeriods, error) {
	now := time.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	rows, err := changeRows(ctx, q, f, month, startOfWeek(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out ChangePeriods
	for rows.Next() {
		var outcome, verdict string
		var human, currentMonth, currentWeek bool
		var n int64
		if err := rows.Scan(&outcome, &verdict, &human, &currentMonth, &currentWeek,
			&n); err != nil {
			return nil, err
		}
		out.add(outcome, verdict, human, currentMonth, currentWeek, n)
	}
	return &out, rows.Err()
}
