package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/rca"
	"github.com/pg-sage/sidecar/internal/sre"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Only the probe input is scripted. Use the actual detector, episode sink,
// engine, manual-resolution sync and store. No background persistence race.
type signalWaitProbe struct {
	at    time.Time
	state string
}

func (p *signalWaitProbe) Run(_ context.Context, id probes.ID, _ probes.Args) probes.Result {
	r := probes.Result{ProbeID: id, Status: probes.StatusEmpty, ObservedAt: p.at}
	if id != probes.LWLockWaits || p.state == "cool" {
		return r
	}
	if p.state == "failed" {
		r.Status, r.Reason = probes.StatusError, "statement_timeout"
		return r
	}
	r.Status, r.Truncated = probes.StatusOK, p.state == "clipped"
	r.Rows = []probes.Row{{"wait_event_type": "LWLock", "wait_event": "WALWrite",
		"query_id": nil, "in_current_database": true, "backends": int64(8),
		"active_backends": int64(10)}}
	if p.state == "buffer" {
		r.Rows[0]["wait_event_type"], r.Rows[0]["wait_event"] = "Buffer", "BufferShared"
		r.Rows[0]["backends"], r.Rows[0]["active_backends"] = int64(12), int64(14)
	}
	if p.state == "malformed" {
		delete(r.Rows[0], "wait_event_type")
	}
	return r
}

type waitIncidentTrial struct {
	engine *rca.Engine
	poll   func(string) string
	cycle  func()
	manual func(string)
	rows   func(string) (int, int)
}

func waitTrial(t *testing.T) waitIncidentTrial {
	t.Helper()
	pool, ctx, db, _, _ := episodeFixture(t)
	cfg := composedConfig("standalone")
	cfg.RCA.ResolutionCycles = 2
	log := func(string, string, ...any) {}
	eng := rca.NewEngine(&cfg.RCA, log)
	eng.WithDatabaseName(db)
	p := &signalWaitProbe{at: time.Now().Add(-time.Minute)}
	d, err := sre.NewReactiveDetector(p, db, sre.DefaultDetectorConfig(), log)
	if err != nil {
		t.Fatal(err)
	}
	d.WithIncidents(newEpisodeIncidents(eng, pool, log))
	cycle := func() {
		snap := &collector.Snapshot{CollectedAt: time.Now()}
		eng.AnalyzeContext(ctx, snap, nil, cfg, nil)
		if err := eng.PersistIncidents(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	for range 4 {
		cycle()
	}
	poll := func(state string) string {
		p.at, p.state = p.at.Add(time.Second), state
		got, err := d.Triggers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 {
			return ""
		}
		if len(got) != 1 || got[0].Kind != sre.TriggerLWLock || got[0].IncidentID == "" {
			t.Fatalf("unlinked detector output: %+v", got)
		}
		return got[0].IncidentID
	}
	return waitIncidentTrial{eng, poll, cycle, resolveWait(t, ctx, pool, db),
		waitRows(t, ctx, pool, db)}
}

func resolveWait(t *testing.T, ctx context.Context, pool *pgxpool.Pool, db string) func(string) {
	return func(id string) {
		tag, err := pool.Exec(ctx, `UPDATE sage.incidents SET resolved_at=now(),
            resolved_by='operator',resolution_reason='acknowledged'
            WHERE id=$1::uuid AND database_name=$2 AND resolved_at IS NULL`, id, db)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("manual resolution: %v %v", tag, err)
		}
	}
}

func waitRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	db string) func(string) (int, int) {
	return func(id string) (int, int) {
		var total, active int
		err := pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER (
            WHERE id=$1::uuid AND resolved_at IS NULL) FROM sage.incidents
            WHERE database_name=$2`, id, db).Scan(&total, &active)
		if err != nil {
			t.Fatal(err)
		}
		return total, active
	}
}

func openWaitIncident(t *testing.T, w waitIncidentTrial) string {
	t.Helper()
	if w.poll("hot") != "" || w.poll("hot") != "" {
		t.Fatal("premature incident")
	}
	id := w.poll("hot")
	w.cycle()
	if total, n := w.rows(id); id == "" || total != 1 || n != 1 {
		t.Fatalf("open id=%q total=%d active=%d", id, total, n)
	}
	return id
}

func TestSignalLifecycleWaitIncident(t *testing.T) {
	for _, state := range []string{"clipped", "failed", "malformed"} {
		t.Run(state, func(t *testing.T) {
			w := waitTrial(t)
			id := openWaitIncident(t, w)
			before := w.engine.ActiveIncidents()[0]
			for _, reading := range []string{state, state, "hot", "hot"} {
				if got := w.poll(reading); got != "" {
					t.Fatalf("gap issued trigger %q", got)
				}
				w.cycle()
				w.cycle() // The two loops need not run at the same rate.
			}
			open := w.engine.ActiveIncidents()
			if len(open) != 1 || open[0].ID != id ||
				!open[0].LastDetectedAt.Equal(before.LastDetectedAt) {
				t.Errorf("gap changed the incident or invented a reading: %+v", open)
			}
			if got := w.poll("hot"); got != id {
				t.Fatalf("refresh=%q, want %q", got, id)
			}
			w.cycle()
			if total, n := w.rows(id); total != 1 || n != 1 {
				t.Fatalf("renewed heat lost active incident: total=%d active=%d", total, n)
			}
			after := w.engine.ActiveIncidents()
			if len(after) != 1 || !after[0].LastDetectedAt.After(before.LastDetectedAt) {
				t.Fatalf("complete evidence did not refresh: %+v", after)
			}
			if got := w.poll("cool"); got != "" {
				t.Fatalf("quiet poll returned %s", got)
			}
			w.cycle()
			w.cycle()
			if total, n := w.rows(id); total != 1 || n != 0 {
				t.Fatalf("confirmed quiet did not resolve: total=%d active=%d", total, n)
			}
		})
	}
}

func TestSignalLifecycleManualResolution(t *testing.T) {
	w := waitTrial(t)
	id := openWaitIncident(t, w)
	w.poll("clipped")
	w.manual(id)
	w.cycle()
	for range 4 {
		if got := w.poll("hot"); got != "" {
			t.Errorf("manual resolution still emitted stale trigger %q", got)
		}
		w.cycle()
	}
	if total, n := w.rows(id); total != 1 || n != 0 || len(w.engine.ActiveIncidents()) != 0 {
		t.Fatalf("manual resolution changed: total=%d active=%d", total, n)
	}
}
