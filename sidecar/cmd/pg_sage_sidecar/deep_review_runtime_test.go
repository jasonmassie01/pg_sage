package main

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/trigger"
)

func TestDeepReviewSchedulerColdStartAndResume(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rt := reviewRuntime(t, ctx, "deep_wiring", true)
	rt.cfg.Review.DeepReview.Enabled = true
	db := rt.spec.Name
	pool := rt.spec.Pool
	store := trigger.NewStore(pool)
	trigger.Default.Register(db, store, rt.cfg.Review.LargeTableBytes)
	defer trigger.Default.Unregister(db, store)
	if err := trigger.Default.PreUpgrade(ctx, db, 18, "pg_upgrade", time.Now()); err != nil {
		t.Fatal(err)
	}
	scheduler := rt.reviewScheduler(store)
	scheduler.Sources = nil
	if _, err := scheduler.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := coordinator.Latest(ctx, pool, db)
	if err != nil || v == nil || v.State != "waiting_observation" || v.RunID <= 0 ||
		len(v.Stages) < 11 || v.Pack == "" || v.RemainingCalls >= 20 {
		t.Fatalf("scheduled investigation: %+v %v", v, err)
	}
	var linked bool
	err = pool.QueryRow(ctx, `SELECT pack_hash=$2 AND window_end>window_start
  FROM sage.review_run WHERE id=$1`, v.RunID, v.Pack).Scan(&linked)
	if err != nil || !linked {
		t.Fatalf("missing review evidence link: %v %v", linked, err)
	}
	if other, err := coordinator.Latest(ctx, pool, "hidden"); other != nil || err != nil {
		t.Fatalf("cross database: %+v %v", other, err)
	}
	assertDeepStages(t, v)
	checkResume(t, ctx, rt, v)
}

func assertDeepStages(t *testing.T, v *coordinator.View) {
	t.Helper()
	got := map[string]string{}
	for _, s := range v.Stages {
		got[s.Name] = s.State
		if s.State == "failed" {
			t.Errorf("failed stage: %+v", s)
		}
	}
	for _, name := range []string{"grade", "discovery", "pack", "indexes", "autovacuum",
		"config", "connections", "schemadebt", "planstability", "capacity", "candidates",
		"model", "experiment", "decision"} {
		if got[name] == "" {
			t.Errorf("missing %s stage in %v", name, got)
		}
	}
	if got["experiment"] != "skipped" || got["discovery"] != "partial" {
		t.Fatalf("misleading cold start stages %v", got)
	}
}

func checkResume(t *testing.T, ctx context.Context, rt *databaseRuntime, v *coordinator.View) {
	t.Helper()
	db, pool := rt.spec.Name, rt.spec.Pool
	var err error
	if _, err = pool.Exec(ctx, `INSERT INTO sage.query_rollup_hourly
  (queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,temp_blks_read,
   temp_blks_written,wal_bytes,epoch_break,pairs)
  SELECT 42,date_trunc('hour',now())-n*interval '1h',30,
   CASE WHEN n=1 THEN 240 ELSE 60 END,1,0,0,0,0,0,false,10
   FROM generate_series(1,2)n`); err != nil {
		t.Fatal(err)
	}
	if err = coordinator.Control(ctx, pool, db, v.RunID, "resume"); err != nil {
		t.Fatal(err)
	}
	if err = rt.deepCoordinator().Resume(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := coordinator.Latest(ctx, pool, db)
	if err != nil || got.RunID != v.RunID || got.State != "concluded" || got.Revision <= v.Revision ||
		got.RemainingCalls >= v.RemainingCalls || got.Discovery.QueryID != "42" ||
		got.Discovery.Ratio != 4 || got.Discovery.Calls != 30 ||
		got.Discovery.Source != "sage.query_rollup_hourly" ||
		got.Discovery.PriorCalls != 30 || got.Discovery.PriorExecMS != 60 ||
		got.Discovery.RecentExecMS == nil || *got.Discovery.RecentExecMS != 240 ||
		got.Discovery.PriorPairs != 10 ||
		got.Discovery.RecentPairs != 10 {
		t.Fatalf("resume %+v %v", got, err)
	}
	pilot := got.Discovery.Pilot
	if pilot == nil || pilot.Status != "observe" || !pilot.AdvisoryOnly ||
		pilot.Proposal != nil || pilot.QueryID != "42" || len(pilot.Revision) != 64 {
		t.Fatalf("unsubstantiated decision: %+v", pilot)
	}
	if err = coordinator.Control(ctx, pool, db, v.RunID, "cancel"); err == nil {
		t.Fatal("cancelled terminal review")
	}
}

func TestDeepReviewDisabledAndCancelled(t *testing.T) {
	ctx := context.Background()
	rt := reviewRuntime(t, ctx, "deep_stop", true)
	run := trigger.Run{Database: rt.spec.Name,
		Triggers: []trigger.Trigger{{Kind: trigger.KindCalendar}}}
	if _, err := rt.reviewTriggerReviewer().Review(ctx, run); err != nil {
		t.Fatal(err)
	}
	p := rt.spec.Pool
	if v, err := coordinator.Latest(ctx, p, run.Database); v != nil || err != nil {
		t.Fatalf("disabled review created investigation: %+v %v", v, err)
	}
	rt.cfg.Review.DeepReview.Enabled = true
	id, err := rt.reviewTriggerReviewer().Review(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	if err = coordinator.Control(ctx, p, "other", id, "cancel"); err == nil {
		t.Fatal("cross-scope cancel")
	}
	if err = coordinator.Control(ctx, p, run.Database, id, "cancel"); err != nil {
		t.Fatal(err)
	}
	if err = rt.deepCoordinator().Resume(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := coordinator.Latest(ctx, p, run.Database)
	if err != nil || v == nil || v.State != "cancelled" {
		t.Fatalf("cancelled: %+v %v", v, err)
	}
}
