package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestObserveRoundsThroughPromotion(t *testing.T) {
	ctx, pool := t.Context(), newLifecyclePool(t)
	db := lifecycleDatabases(t, pool)
	in := validInput()
	id, err := db.CreateObserveOnly(ctx, in, 1)
	if err != nil || id <= 0 {
		t.Fatalf("observe-only id = %d, %v", id, err)
	}
	if r, ok, err := db.LatestObserveRound(ctx); err != nil || ok || r.ID != 0 {
		t.Fatalf("before first round = %+v, %t, %v", r, ok, err)
	}
	if sw, ok, err := db.ObserveSweepByName(ctx, in.Name); err != nil || !ok || sw != nil {
		t.Fatalf("known, unswept member = %+v, %t, %v", sw, ok, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	cutoff := now.Add(-30 * 24 * time.Hour)
	for _, at := range []time.Time{cutoff.Add(-time.Microsecond), cutoff, now} {
		if rid, err := db.BeginObserveRound(ctx, at, 1); err != nil || rid == 0 {
			t.Fatalf("start round at %s = %d, %v", at, rid, err)
		}
	}
	r, ok, err := db.LatestObserveRound(ctx)
	if err != nil || !ok || !r.StartedAt.Equal(now) || !r.FinishedAt.IsZero() || r.Members != 1 {
		t.Fatalf("newest pending round = %+v, %t, %v", r, ok, err)
	}
	verifySweepReplacement(t, db, id, r)
	verifyRoundRetention(t, db, r, cutoff)
	verifyObserveCancellation(t, db, id)
	verifyObservePromotion(t, db, id)
}

func verifySweepReplacement(t *testing.T, db *DatabaseStore, id int, r ObserveRound) {
	ctx := t.Context()
	name := validInput().Name
	sw := ObserveSweep{DatabaseID: id, RoundID: r.ID, SweptAt: r.StartedAt, DurationMS: -7}
	if err := db.RecordObserveSweep(ctx, sw); !errors.Is(err, ErrValidation) {
		t.Fatalf("empty sweep status = %v", err)
	}
	sw.Status, sw.Error = ObserveUnreachable, "timeout"
	if err := db.RecordObserveSweep(ctx, sw); err != nil {
		t.Fatal(err)
	}
	sw.Status, sw.Grade = ObserveFailed, json.RawMessage(`{`)
	if err := db.RecordObserveSweep(ctx, sw); err == nil {
		t.Fatal("accepted malformed grade JSON")
	}
	old, ok, err := db.ObserveSweepByName(ctx, name)
	if err != nil || !ok || old == nil || old.Status != ObserveUnreachable || old.Error != "timeout" ||
		old.DurationMS != 0 || string(old.Grade) != "{}" {
		t.Fatalf("after rejected replacement = %+v, %t, %v", old, ok, err)
	}
	sw.Status, sw.Error, sw.Letter = ObserveOK, "", "A"
	sw.SweptAt = r.StartedAt.Add(time.Second)
	sw.Grade, sw.DurationMS = json.RawMessage(`{"ok":true}`), 7
	if err := db.RecordObserveSweep(ctx, sw); err != nil {
		t.Fatal(err)
	}
	rows, err := db.ObserveSweeps(ctx)
	if err != nil || len(rows) != 1 || rows[0].DatabaseID != id || rows[0].RoundID != r.ID ||
		!rows[0].SweptAt.Equal(sw.SweptAt) || rows[0].Error != "" || rows[0].Letter != "A" ||
		rows[0].DurationMS != 7 || rows[0].Status != ObserveOK {
		t.Fatalf("retry should replace failure = %+v, %v", rows, err)
	}
	var grade struct{ OK bool }
	if err := json.Unmarshal(rows[0].Grade, &grade); err != nil || !grade.OK {
		t.Fatalf("replacement grade = %s, %v", rows[0].Grade, err)
	}
}

func verifyRoundRetention(t *testing.T, db *DatabaseStore, r ObserveRound, cutoff time.Time) {
	ctx := t.Context()
	r.OK, r.MaxConcurrent, r.FinishedAt = 1, 1, r.StartedAt.Add(time.Minute)
	if err := db.FinishObserveRound(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.LatestObserveRound(ctx)
	if err != nil || !ok || got.ID != r.ID || got.OK != 1 || got.MaxConcurrent != 1 ||
		!got.FinishedAt.Equal(r.FinishedAt) || got.Unreachable != 0 || got.Failed != 0 {
		t.Fatalf("completed round = %+v, %t, %v", got, ok, err)
	}
	var oldest time.Time
	var count int
	err = db.pool.QueryRow(ctx, `SELECT min(started_at), count(*) FROM sage.observe_rounds`).
		Scan(&oldest, &count)
	if err != nil || count != 2 || !oldest.Equal(cutoff) {
		t.Fatalf("retained %d rounds since %v, %v", count, oldest, err)
	}
}

func verifyObserveCancellation(t *testing.T, db *DatabaseStore, id int) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, single := db.ObserveSweepByName(ctx, validInput().Name)
	_, sweeps := db.ObserveSweeps(ctx)
	_, _, latest := db.LatestObserveRound(ctx)
	_, start := db.BeginObserveRound(ctx, time.Now(), 1)
	_, members := db.ObserveOnlyMembers(ctx)
	_, count := db.CountTier(ctx, TierObserveOnly)
	for op, err := range map[string]error{
		"single": single, "sweeps": sweeps, "start": start, "latest": latest,
		"members": members, "count": count, "promote": db.SetTier(ctx, id, TierFull),
		"finish": db.FinishObserveRound(ctx, ObserveRound{ID: 1}),
		"record": db.RecordObserveSweep(ctx, ObserveSweep{DatabaseID: id, Status: ObserveFailed}),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled %s = %v", op, err)
		}
	}
}

func verifyObservePromotion(t *testing.T, db *DatabaseStore, id int) {
	ctx := t.Context()
	members, err := db.ObserveOnlyMembers(ctx)
	if err != nil || len(members) != 1 || members[0].ID != id || members[0].RunsRuntime() {
		t.Fatalf("before promotion = %+v, %v", members, err)
	}
	if err := db.SetTier(ctx, id, ""); !errors.Is(err, ErrValidation) {
		t.Fatalf("empty tier = %v", err)
	}
	if err := db.SetTier(ctx, -1, TierFull); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bad id = %v", err)
	}
	// Two reconcilers observing the same promotion should both see a full
	// member and use only one slot.
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- db.SetTier(ctx, id, TierFull) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	got, err := db.Get(ctx, id)
	if err != nil || got == nil || !got.RunsRuntime() {
		t.Fatalf("after promotion = %+v, %v", got, err)
	}
	if sw, ok, err := db.ObserveSweepByName(ctx, got.Name); err != nil || ok || sw != nil {
		t.Fatalf("sweep hidden after promotion = %+v, %t, %v", sw, ok, err)
	}
	for tier, want := range map[string]int{TierFull: 1, TierObserveOnly: 0} {
		if n, err := db.CountTier(ctx, tier); err != nil || n != want {
			t.Fatalf("%s count = %d, %v", tier, n, err)
		}
	}
}
