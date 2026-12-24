package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/store"
)

// AskChecks shares the Home state machine and the live issue, permission and
// recovery readers. Nothing here submits SQL provided by a person or a model.
func AskChecks(mgr *fleet.DatabaseManager, cfg *config.Config, control *pgxpool.Pool,
	db string) func(context.Context, string) string {
	return func(ctx context.Context, id string) string {
		away := "pg_sage cannot reach " + db + "."
		if id == "slow" {
			away += " Query times cannot be checked now."
		}
		if mgr == nil {
			return away
		}
		inst := mgr.GetInstance(db)
		row, ok := mgr.InstanceStatus(db)
		if !ok || inst == nil || inst.Pool == nil || row.Status == nil || !row.Status.Connected {
			return away
		}
		reg := bindCardRegistration(inst)
		ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		h := homeDatabase(row)
		c := checkReader{mgr, inst, cfg, control, h, time.Now().UTC()}
		reply := c.read(ctx, id)
		if !reg.current(mgr) {
			return "The connection to " + db + " changed. Ask again."
		}
		if h.Seen != nil && c.now.Sub(*h.Seen) > 15*time.Minute {
			reply = "As of " + h.Seen.UTC().Format("2 Jan 2006 15:04 UTC") + " — " + reply
		}
		return reply
	}
}

type checkReader struct {
	mgr     *fleet.DatabaseManager
	inst    *fleet.DatabaseInstance
	cfg     *config.Config
	control *pgxpool.Pool
	home    homeStatus
	now     time.Time
}

func (c checkReader) read(ctx context.Context, id string) string {
	switch id {
	case "ok":
		return c.home.Sentence
	case "next":
		if c.home.State == "cant_tell" {
			return c.home.Sentence
		}
		report := collectCases(ctx, c.mgr, c.inst.Name)
		for _, row := range rankedIssues(report.Cases) {
			card := issueCard(row)
			if card.Todo != "" {
				return card.Title + " " + card.Todo
			}
		}
		if len(report.Unavailable) > 0 {
			return "Some issues could not be read. Check the database connection."
		}
		return c.waiting(ctx)
	case "backup":
		return c.backups(ctx)
	case "space":
		return c.space(ctx)
	case "waiting":
		return c.waiting(ctx)
	case "last", "week":
		return c.changes(ctx, id)
	case "alone":
		return c.alone(ctx)
	case "slow":
		return c.slow(ctx)
	case "told":
		return c.told(ctx)
	}
	return "Choose one of the suggested questions."
}

func (c checkReader) waiting(ctx context.Context) string {
	list, err := store.NewActionStore(c.inst.Pool).ListPending(ctx, nil)
	if err != nil {
		return "The list of waiting changes could not be read."
	}
	if len(list) == 0 {
		return "Nothing waits for you."
	}
	if len(list) == 1 {
		return "One change is waiting for your decision. Review it in Changes."
	}
	return fmt.Sprintf("%d changes are waiting for you. Review them in Changes.", len(list))
}

func (c checkReader) backups(ctx context.Context) string {
	s, err := backupStore(ctx, c.inst)
	if err != nil {
		return "Could not confirm the backup settings for this database."
	}
	a, err := s.Read(ctx)
	if err != nil {
		return "The backup record could not be read."
	}
	d := drillReads{cfg: c.cfg, results: func(string) *pgxpool.Pool { return c.control }}
	return d.backupView(ctx, bindCardRegistration(c.inst), a, false, c.now).Text
}

func (c checkReader) alone(ctx context.Context) string {
	e := c.inst.Executor
	if e == nil || !e.ExecutorEnabled() {
		return "Automatic changes are disabled."
	}
	if c.home.Stopped == nil || *c.home.Stopped {
		return "Automatic changes are on hold."
	}
	if e.PermissionStore() == nil {
		return "Could not confirm the current permission."
	}
	r, err := e.PermissionStore().Read(ctx)
	if err != nil {
		return "Could not confirm the current permission."
	}
	var names []string
	for _, kind := range permission.Kinds() {
		dec := permission.Decide(permission.Input{Kind: kind, Permission: r.Level,
			LearningDay: r.Day(c.now), Validated: true, Privileged: true})
		if dec.Verdict == permission.Run {
			names = append(names, kindNames[kind])
		}
	}
	if len(names) == 0 {
		return "Nothing automatically. Your current choice is " + string(r.Level) + "."
	}
	return "When all safety and policy checks pass, your permission allows these tasks. " +
		strings.Join(names, ". ") + ". Other changes need approval."
}

func (c checkReader) space(ctx context.Context) string {
	const unknown = "pg_sage does not know the disk size. Confirm it in Settings under Backups."
	if s, err := backupStore(ctx, c.inst); err == nil {
		if a, err := s.Read(ctx); err == nil && a.DiskHostAt != nil &&
			!c.now.Before(*a.DiskHostAt) && c.now.Before(a.DiskHostAt.AddDate(0, 0, 180)) {
			return "You told us your host watches the disk. Check free space in the hosting console."
		}
	}
	if c.inst.DiskCapacity == nil {
		return unknown
	}
	cap := c.inst.DiskCapacity(ctx)
	if cap.Bytes <= 0 {
		return unknown
	}
	var used int64
	err := c.inst.Pool.QueryRow(ctx,
		"/* pg_sage */ SELECT pg_database_size(current_database())").Scan(&used)
	if err != nil {
		return "The disk size is known but usage could not be measured."
	}
	return fmt.Sprintf("This database uses %.1f GiB of a %.1f GiB disk. "+
		"Other databases and files may use the rest. Check the host for exact free space.",
		float64(used)/(1<<30), cap.Bytes/(1<<30))
}

func (c checkReader) changes(ctx context.Context, id string) string {
	const failed = "The change history could not be read."
	if id == "week" {
		var n, helped, undone int
		err := c.inst.Pool.QueryRow(ctx, `/* pg_sage */ SELECT count(*),
   count(*) FILTER(WHERE outcome='improved'),
   count(*) FILTER(WHERE outcome IN ('rolled_back','reverted'))
   FROM sage.action_log WHERE executed_at>=now()-interval '7 days'`).Scan(&n, &helped, &undone)
		if err != nil {
			return failed
		}
		if n == 0 {
			return "No changes were recorded in the last seven days."
		}
		return fmt.Sprintf("Change records in seven days · %d. Confirmed improvements · %d. "+
			"Undone · %d.", n, helped, undone)
	}
	var result string
	var when time.Time
	err := c.inst.Pool.QueryRow(ctx, `/* pg_sage */ SELECT outcome,executed_at
 FROM sage.action_log ORDER BY executed_at DESC,id DESC LIMIT 1`).Scan(&result, &when)
	if errors.Is(err, pgx.ErrNoRows) {
		return "pg_sage has made no changes here yet."
	}
	if err != nil {
		return failed
	}
	label := map[string]string{"improved": "The measurement showed an improvement.",
		"reverted": "The change was undone.", "rolled_back": "The change was undone.",
		"failed": "The change failed.", "regressed": "The measurement got worse.",
		"pending": "The result is still pending."}[result]
	if label == "" {
		label = "There is no measured improvement to report."
	}
	return "Last action on " + when.UTC().Format("2 Jan 2006 15:04 UTC") + ". " + label
}

func (c checkReader) slow(ctx context.Context) string {
	var share *float64
	err := histstore.Resolve(c.inst.Pool).QueryRow(ctx, `/* pg_sage */ WITH deltas AS (
 SELECT queryid, total_exec_time -
   lag(total_exec_time) OVER tracked AS elapsed,
   calls - lag(calls) OVER tracked AS calls_delta
 FROM sage.query_store q WHERE {db:q} AND q.captured_at>=now()-interval '15 minutes'
 WINDOW tracked AS (PARTITION BY queryid ORDER BY captured_at,id)
 ), recent AS (
 SELECT queryid,sum(elapsed) AS total FROM deltas
 GROUP BY queryid HAVING bool_and(elapsed>=0 AND calls_delta>=0)
 )
 SELECT max(total)*100/nullif(sum(total),0) FROM recent`).Scan(&share)
	if err != nil || share == nil {
		return "pg_sage cannot see recent query times here. Setup shows how to turn that on."
	}
	return fmt.Sprintf("One query used %.1f%% of tracked query time in the last 15 minutes. "+
		"Check slow queries for its trend before deciding whether to change it.", *share)
}

func (c checkReader) told(ctx context.Context) string {
	pool := c.control
	if pool == nil {
		pool = c.inst.Pool
	}
	var active bool
	err := pool.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS(
  SELECT 1 FROM sage.notification_channels c JOIN sage.notification_rules r ON r.channel_id=c.id
  WHERE r.enabled AND c.enabled AND r.delivery_class='page'
   AND (cardinality(c.databases)=0 OR $1=ANY(c.databases)))`, c.home.Name).Scan(&active)
	if err != nil {
		return "Could not check how to reach you. Review Notifications."
	}
	if !active {
		return "No active channel for urgent alerts was found. Set one up in Notifications."
	}
	if pool == c.inst.Pool {
		return "Alerts are configured here. A local outage can also stop those alerts. " +
			"Use an independent monitor for outages."
	}
	return "An urgent alert route is configured. Send a test from Notifications to confirm delivery."
}
