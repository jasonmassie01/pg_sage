//go:build integration

package tuner_test

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
	"github.com/pg-sage/sidecar/internal/tuner"
)

// Check the generated mutation, not the planner's response to a hint.
const hintObjects = `CREATE TABLE public.orders(id int);
 INSERT INTO public.orders SELECT generate_series(1,200)`

func TestProducerHintContracts(t *testing.T) {
	ctx := t.Context()
	db := testdb.NewHintDatabase(t)
	if _, err := db.Exec(ctx, hintObjects); err != nil {
		t.Fatal(err)
	}
	if err := schema.Bootstrap(ctx, db); err != nil {
		t.Fatal(err)
	}
	tu := tuner.New(db, tuner.TunerConfig{}, &tuner.HintPlanAvailability{
		ApplicationEffect: true, HintTableReady: true}, func(string, string, ...any) {})
	if f := tu.ContractHint(ctx, 102, tuner.HintUnverifiable); f.RecommendedSQL != "" ||
		f.RollbackSQL != "" || f.Detail["hint_evidence"] == nil {
		t.Fatalf("unverified %+v", f)
	}
	f := tu.ContractHint(ctx, 101, tuner.HintChanged)
	proof.Check(t, "apply_query_hint", f.RecommendedSQL, f.RollbackSQL)
	const owned = `SELECT EXISTS (SELECT FROM hint_plan.hints WHERE query_id=101
 AND application_name='' AND hints='SeqScan(o)')`
	proof.RoundTrip(t, db, f.RecommendedSQL, f.RollbackSQL, owned)
	if _, err := db.Exec(ctx, f.RecommendedSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE sage.query_hints SET status='retired' WHERE queryid=101;
 INSERT INTO hint_plan.hints(query_id,application_name,hints) VALUES(101,'app','IndexScan(o)')`); err != nil {
		t.Fatal(err)
	}
	retired := tu.ContractRetirements(ctx)
	if len(retired) != 1 || retired[0].RecommendedSQL != f.RollbackSQL ||
		retired[0].RollbackSQL != f.RecommendedSQL || retired[0].Detail["retire_guard"] == nil {
		t.Fatalf("missing inverse or revision %+v", retired)
	}
	proof.Check(t, "retire_query_hint", retired[0].RecommendedSQL, retired[0].RollbackSQL)
	proof.RoundTrip(t, db, retired[0].RecommendedSQL, retired[0].RollbackSQL,
		`SELECT NOT EXISTS(SELECT FROM hint_plan.hints WHERE query_id=101 AND application_name='')
 AND EXISTS(SELECT FROM hint_plan.hints WHERE query_id=101 AND application_name='app')`)
}

func TestProducerAgentHintAndSingleRefresh(t *testing.T) {
	ctx := t.Context()
	db := testdb.NewHintDatabase(t)
	if _, err := db.Exec(ctx, hintObjects); err != nil {
		t.Fatal(err)
	}
	if err := schema.Bootstrap(ctx, db); err != nil {
		t.Fatal(err)
	}
	tu := tuner.New(db, tuner.TunerConfig{}, &tuner.HintPlanAvailability{
		ApplicationEffect: true, HintTableReady: true}, func(string, string, ...any) {})
	p := tuner.HintProposal{QueryID: 151, Query: "SELECT * FROM public.orders o", Hint: "SeqScan(o)"}
	f, err := tu.CheckHint(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	proof.Check(t, "apply_query_hint", f.RecommendedSQL, f.RollbackSQL)
	proof.RoundTrip(t, db, f.RecommendedSQL, f.RollbackSQL,
		`SELECT EXISTS (SELECT FROM hint_plan.hints WHERE query_id=151 AND hints='SeqScan(o)')`)
	if _, err := db.Exec(ctx, `INSERT INTO hint_plan.hints(query_id,application_name,hints)
 VALUES(151,'app','IndexScan(o)')`); err != nil {
		t.Fatal(err)
	}
	if f, err := tu.CheckHint(ctx, p); !errors.Is(err, tuner.ErrForeignHint) || f.RecommendedSQL != "" {
		t.Fatalf("overwrote operator scope %+v %v", f, err)
	}
	stale := tu.ContractStaleStats()
	if len(stale) != 1 {
		t.Fatalf("duplicate refresh %+v", stale)
	}
	proof.Check(t, "analyze_table", stale[0].RecommendedSQL, stale[0].RollbackSQL)
	if _, err := db.Exec(ctx, stale[0].RecommendedSQL); err != nil {
		t.Fatal(err)
	}
	var rows float64
	if err := db.QueryRow(ctx, `SELECT reltuples FROM pg_class
 WHERE oid='public.orders'::regclass`).Scan(&rows); err != nil || rows != 200 {
		t.Fatalf("statistics rows %.0f %v", rows, err)
	}
}
