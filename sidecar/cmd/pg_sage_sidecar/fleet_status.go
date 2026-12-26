package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// startInstanceWorker registers a goroutine with the database runtime before
// starting it, so removal can cancel and drain every instance-owned worker.
func startInstanceWorker(workers *sync.WaitGroup, run func()) {
	workers.Add(1)
	go func() {
		defer workers.Done()
		run()
	}()
}

// resetFleetBudgetDaily resets the per-database LLM token budget at each
// UTC midnight (F5). A 24h ticker drifted with process start time.
func resetFleetBudgetDaily(ctx context.Context, b *fleet.FleetBudget) {
	for {
		timer := time.NewTimer(durationUntilNextUTCMidnight(time.Now()))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			b.ResetDaily()
		}
	}
}

// durationUntilNextUTCMidnight is strictly positive: at exactly midnight the
// next reset is 24h away.
func durationUntilNextUTCMidnight(now time.Time) time.Duration {
	utc := now.UTC()
	next := time.Date(utc.Year(), utc.Month(), utc.Day()+1, 0, 0, 0, 0, time.UTC)
	return next.Sub(utc)
}

// findingCountsEvery spaces the count-only status refreshes between
// orchestrator cycles: the first look, agent posture and other startup
// work write findings after publish, and a cycle is one analyzer interval.
var findingCountsEvery = 30 * time.Second

// statusQueryTimeout bounds each status read on the monitored database.
const statusQueryTimeout = 5 * time.Second

// openIncidentsSQL counts unresolved incidents by severity (cases-11).
const openIncidentsSQL = `SELECT severity, count(*)
	   FROM sage.incidents
	  WHERE resolved_at IS NULL
	  GROUP BY severity`

func updateInstanceFindings(
	ctx context.Context,
	inst *fleet.DatabaseInstance,
) {
	refreshCollectionStatus(ctx, inst)
	dbPool := inst.Pool
	if dbPool == nil {
		return
	}
	queryCtx, cancel := context.WithTimeout(ctx, statusQueryTimeout)
	defer cancel()
	counts, err := readFindingCounts(queryCtx, dbPool)
	if err != nil {
		logWarn("fleet", "db %q: findings query: %v", inst.Name, err)
		// Incidents were not refreshed either: never leave a stale zero.
		inst.UpdateStatus(func(s *fleet.InstanceStatus) {
			applyIncidentCounts(s, severityCounts{}, err)
		})
		if inst.SnapshotStatus().Reach.Checked.IsZero() {
			markInstanceConnectivity(ctx, inst, dbPool)
		}
		return
	}
	incidents, incErr := readIncidentCounts(queryCtx, dbPool)
	if incErr != nil {
		logWarn("fleet", "db %q: incident counts unknown: %v", inst.Name, incErr)
	}
	now := time.Now()
	inst.UpdateStatus(func(s *fleet.InstanceStatus) {
		s.PendingChanges = counts.pending
		s.FindingsOpen = counts.open
		s.FindingsCritical = counts.critical
		s.FindingsWarning = counts.warning
		s.FindingsInfo = counts.info
		applyIncidentCounts(s, incidents, incErr)
		if inst.Analyzer != nil {
			s.AnalyzerLastRun = inst.Analyzer.LastSuccess()
		}
		s.LastSeen = now
		if s.Reach.Checked.IsZero() {
			s.Connected = true
			s.Error = ""
		}
		s.Phase = "running"
		if fleetLLMBudget != nil {
			s.LLMTokensUsed = fleetLLMBudget.Used(inst.Name)
		}
	})
}

// refreshFindingCounts re-reads the open finding and incident counts of
// the named instance between orchestrator cycles. Connectivity stays
// with the cycle. It returns the error it last logged,
// so a lasting failure is logged once rather than on every refresh.
func refreshFindingCounts(ctx context.Context, name, logged string) string {
	if fleetMgr == nil {
		return ""
	}
	inst := fleetMgr.GetInstance(name)
	if inst == nil || inst.Pool == nil {
		return ""
	}
	queryCtx, cancel := context.WithTimeout(ctx, statusQueryTimeout)
	defer cancel()
	counts, err := readFindingCounts(queryCtx, inst.Pool)
	if err == nil {
		var incidents severityCounts
		incidents, err = readIncidentCounts(queryCtx, inst.Pool)
		inst.UpdateStatus(func(s *fleet.InstanceStatus) {
			s.PendingChanges = counts.pending
			s.FindingsOpen, s.FindingsCritical = counts.open, counts.critical
			s.FindingsWarning, s.FindingsInfo = counts.warning, counts.info
			applyIncidentCounts(s, incidents, err)
			// The first analysis ends between two cycles. Without its time,
			// Home calls the checks of a new install missing for ten minutes.
			if last := inst.Analyzer.LastSuccess(); !last.IsZero() {
				s.AnalyzerLastRun = last
			}
		})
	}
	if err == nil || ctx.Err() != nil {
		return ""
	}
	if msg := err.Error(); msg != logged {
		logWarn("fleet", "db %q: refreshing finding counts: %v", name, err)
		return msg
	}
	return logged
}

// statusQuerier is the part of a pool the status reads use.
type statusQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readFindingCounts(ctx context.Context, q statusQuerier) (severityCounts, error) {
	rows, err := q.Query(ctx,
		`SELECT severity, count(*)
		   FROM sage.findings
		  WHERE status = 'open' AND category NOT IN
          ('agent_ask','plan_proposal','autonomy_handoff','pressure_job','sre_action','sre_maintenance')
		  GROUP BY severity
        UNION ALL SELECT 'pending_changes',count(*) FROM sage.open_changes
         WHERE status='pending'`)
	if err != nil {
		return severityCounts{}, err
	}
	defer rows.Close()
	return scanSeverityCounts(rows)
}

// readIncidentCounts counts unresolved incidents by severity under the
// status query timeout. Any error, including one that ends the rows
// early, is returned so the caller records the counts as unknown.
func readIncidentCounts(ctx context.Context, q statusQuerier) (severityCounts, error) {
	queryCtx, cancel := context.WithTimeout(ctx, statusQueryTimeout)
	defer cancel()
	rows, err := q.Query(queryCtx, openIncidentsSQL)
	if err != nil {
		return severityCounts{}, fmt.Errorf("open incidents query: %w", err)
	}
	defer rows.Close()
	counts, err := scanSeverityCounts(rows)
	if err != nil {
		return severityCounts{}, fmt.Errorf("reading open incidents: %w", err)
	}
	return counts, nil
}

// applyIncidentCounts records the read counts, or IncidentsUnknown for
// both when the read failed.
func applyIncidentCounts(s *fleet.InstanceStatus, c severityCounts, err error) {
	if err != nil {
		s.IncidentsCritical = fleet.IncidentsUnknown
		s.IncidentsWarning = fleet.IncidentsUnknown
		return
	}
	s.IncidentsCritical = c.critical
	s.IncidentsWarning = c.warning
}

// severityCounts holds open findings by severity; open is the total.
type severityCounts struct {
	open, critical, warning, info, pending int
}

// An incomplete stream cannot prove there are no open issues.
func scanSeverityCounts(rows pgx.Rows) (severityCounts, error) {
	var c severityCounts
	for rows.Next() {
		var sev string
		var cnt int
		if err := rows.Scan(&sev, &cnt); err != nil {
			return severityCounts{}, err
		}
		if sev == "pending_changes" {
			c.pending = cnt
			continue
		}
		c.open += cnt
		switch sev {
		case "critical":
			c.critical = cnt
		case "warning":
			c.warning = cnt
		case "info":
			c.info = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return severityCounts{}, err
	}
	return c, nil
}

// markInstanceConnectivity distinguishes a down database from a query
// error: only a failed ping flips the instance to disconnected, so a
// missing table does not trigger meta-mode reconnect churn (G5-B12).
func markInstanceConnectivity(
	ctx context.Context, inst *fleet.DatabaseInstance, dbPool *pgxpool.Pool,
) {
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pingErr := dbPool.Ping(pingCtx)
	if pingErr == nil {
		return
	}
	logWarn("fleet", "db %q: unreachable: %v", inst.Name, pingErr)
	inst.UpdateStatus(func(s *fleet.InstanceStatus) {
		if s.Reach.Checked.IsZero() {
			s.Connected = false
			s.Error = "The database did not answer."
		}
	})
}
