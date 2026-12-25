package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/rca"
	"github.com/pg-sage/sidecar/internal/selfmonitor"
	"github.com/pg-sage/sidecar/internal/trouble"
)

func writeProblem(s selfmonitor.WritePressure, now time.Time, primary bool) rca.MeasuredProblem {
	p := rca.MeasuredProblem{Signal: "disk_almost_full", Subject: "writes", At: now,
		Title:    "Postgres could not save because the disk is full.",
		Evidence: "Postgres reported a full disk during a pg_sage operation.",
		Recovery: "Writes succeeded and no more failures were seen for 30 minutes."}
	if s.At.IsZero() {
		return p
	}
	switch s.Code {
	case "53100":
	case "25006":
		if !primary {
			return p
		}
		p.Title = "Your host only allows reading."
		p.Evidence = "A write failed and a separate connection confirmed a read-only primary."
	default:
		return p
	}
	p.Known = true
	p.Active = now.Sub(s.At) < 30*time.Minute || !s.Saved.After(s.At)
	return p
}

// No extra queries on a healthy server. Check read-only independently so a
// replica or an intentionally read-only transaction cannot open an incident.
func (rt *databaseRuntime) watchWritePressure(w *selfmonitor.WriteWatch) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	var next, done time.Time
	var confirmed bool
	for {
		select {
		case <-rt.ctx.Done():
			return
		case now := <-tick.C:
			s, disk := w.Observations()
			if !s.At.After(done) || now.Before(next) {
				continue
			}
			if writeProblem(disk, now, false).Active {
				confirmed = false
			} else if s.Code == "25006" && !confirmed {
				readOnly, err := rt.readOnlyPrimary()
				if err != nil {
					continue
				}
				confirmed = readOnly
				if !confirmed && !disk.At.After(done) {
					done = s.At
					continue
				}
			}
			p := preferredWriteProblem(s, disk, now.UTC(), confirmed)
			if !p.Known {
				continue
			}
			rt.inst.UpdateStatus(func(st *fleet.InstanceStatus) {
				st.WriteProblem = ""
				if p.Active {
					st.WriteProblem = p.Title
				}
			})
			if !rt.recordUrgent(p) {
				continue
			}
			next = now.Add(time.Minute)
			if !p.Active {
				confirmed = false
				done = s.At
				next = time.Time{}
			}
		}
	}
}

func (rt *databaseRuntime) recordUrgent(p rca.MeasuredProblem) bool {
	if !currentFleetLeader().IsLeader() {
		return true
	}
	ctx, cancel := context.WithTimeout(rt.ctx, 3*time.Second)
	defer cancel()
	if err := rt.rca.RecordMeasured(ctx, rt.spec.Pool, p); err != nil {
		logWarn("reach", "Could not store %s on %q. Retrying.", p.Signal, rt.spec.Name)
		return false
	}
	return true
}

const copyWaitSQL = `/* pg_sage trouble:copy_wait v1 */
 SELECT a.pid,a.backend_start,a.query_start
 FROM pg_catalog.pg_stat_activity a
 WHERE current_setting('synchronous_standby_names')<>''
 AND a.datname=current_database() AND a.backend_type='client backend'
 AND a.wait_event='SyncRep'
 UNION ALL SELECT 0,now(),now() WHERE NOT pg_has_role('pg_read_all_stats','USAGE')
 ORDER BY 3,1 LIMIT 200`

func readCopyWaiters(ctx context.Context, p *pgxpool.Pool) ([]trouble.CopyWaiter, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := p.Query(ctx, copyWaitSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []trouble.CopyWaiter
	for rows.Next() {
		var w trouble.CopyWaiter
		if err := rows.Scan(&w.PID, &w.Started, &w.Query); err != nil {
			return nil, err
		}
		if w.PID == 0 {
			return nil, fmt.Errorf("reading copy waits requires pg_read_all_stats")
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (rt *databaseRuntime) watchCopyWaits() {
	var track trouble.CopyWatch
	delay := 15 * time.Second
	var opened, checked bool
	for {
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(delay):
			rows, err := readCopyWaiters(rt.ctx, rt.controlPool())
			if rt.ctx.Err() != nil {
				return
			}
			now := time.Now().UTC()
			active := track.Observe(now, rows, err == nil)
			delay = 15 * time.Second
			if len(rows) > 0 || opened {
				delay = 5 * time.Second
			}
			if !active && !opened && checked {
				continue
			}
			p := rca.MeasuredProblem{Signal: "sync_copy_gone", Subject: "synchronous_standby_names",
				Title: "Saves in " + rt.spec.Name + " are waiting for a synchronous copy.",
				Evidence: fmt.Sprintf("%d sessions waiting. Check the synchronous standby setting "+
					"and replica health. Disabling it can lose recent saves after a crash.", len(rows)),
				At: now, Active: active, Known: err == nil && (active || len(rows) == 0),
				Recovery:   "No sessions waited for a synchronous copy for a minute.",
				ClearAfter: time.Minute}
			checked = rt.recordUrgent(p)
			opened = active || rt.rca.MeasuredOpen(p.Signal, p.Subject)
			rt.inst.UpdateStatus(func(st *fleet.InstanceStatus) {
				st.CopyProblem = ""
				if opened {
					st.CopyProblem = p.Title
				}
			})
		}
	}
}

func preferredWriteProblem(s, disk selfmonitor.WritePressure, now time.Time,
	confirmed bool) rca.MeasuredProblem {
	p := writeProblem(disk, now, false)
	if !p.Active && s.Code == "25006" && confirmed {
		return writeProblem(s, now, true)
	}
	return p
}

func (rt *databaseRuntime) readOnlyPrimary() (bool, error) {
	ctx, cancel := context.WithTimeout(rt.ctx, 2*time.Second)
	defer cancel()
	var confirmed bool
	err := rt.controlPool().QueryRow(ctx, `/* pg_sage pressure */ SELECT NOT pg_is_in_recovery()
 AND current_setting('transaction_read_only')::boolean`).Scan(&confirmed)
	return confirmed, err
}
