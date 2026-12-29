package optimizer

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

// Limiting returned rows alone cannot stop a sequential scan of all
// history. Exercise each placement with noise from another database.
func TestImpactIntervalOpeningPlan(t *testing.T) {
	p := histfixture.NewPair(t)
	ctx := t.Context()
	if _, err := p.Monitored.Exec(ctx, "CREATE TABLE public.orders (id int PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	end := time.Now().UTC().Truncate(time.Hour)
	cutoff := end.Add(-priceSpan)
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		store := histstore.Resolve(p.Monitored)
		id := storeDecisionOpening(t, p.Monitored, end)
		p.Noise(t, cutoff.Add(-time.Second))
		tag, err := store.Exec(ctx, `INSERT INTO sage.snapshots(collected_at,category,data{dbcol})
			SELECT $1::timestamptz - (g+300) * interval '1 second', 'system', '{}'{dbval}
			FROM generate_series(1,20000) g`, cutoff)
		if err != nil || tag.RowsAffected() != 20000 {
			t.Fatalf("%v populate history: %v, %v", mode, tag, err)
		}
		if _, err := store.Exec(ctx, "ANALYZE sage.snapshots"); err != nil {
			t.Fatalf("%v analyze fixture: %v", mode, err)
		}
		old, err := readPriceOpening(ctx, store, cutoff)
		if err != nil || old == nil || !old.CollectedAt.Equal(cutoff) ||
			len(old.Tables) != 1 || old.Tables[0].RelID != id || len(old.Indexes) != 1 {
			t.Fatalf("%v did not isolate the measured opening: %v, %v", mode, old, err)
		}
		plan, err := testdb.Explain(ctx, store, "ANALYZE", priceOpeningSQL,
			cutoff.Add(-2*time.Hour), cutoff)
		if err != nil || plan.ActualRows != 3 {
			t.Fatalf("%v expected three category reads: %v, %v", mode, plan.ActualRows, err)
		}
		if !plan.Has(func(n testdb.PlanNode) bool {
			return n.Index != "" && n.ActualLoops > 0 && n.ActualRows > 0
		}) || plan.Has(func(n testdb.PlanNode) bool {
			return n.NodeType == "Seq Scan" && n.ActualLoops > 0
		}) {
			t.Errorf("%v opening read must use the history index: %s", mode, plan)
		}
	}
}

func TestImpactIntervalConcurrentPrices(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	storeDecisionOpening(t, pool, end)
	source := decisionSnapshot(t, pool, end, time.Hour, 5000, false)
	o := pairedDecisionOptimizer(pool, 11)
	tc := impactContext(source)
	before, _, elapsed := source.Tables[0].Activity(0)
	prices := make(chan float64, 8)
	for range cap(prices) {
		go func() {
			prices <- o.dayPrice(t.Context(), tc, IndexSpec{Method: "btree"}, plannerCosts{}, end)
		}()
	}
	for range cap(prices) {
		if price := <-prices; math.Abs(price-250) > 1e-7 {
			t.Errorf("concurrent opening price %v, want 250", price)
		}
	}
	after, _, duration := source.Tables[0].Activity(0)
	if before.NTupIns != 5000 || after.NTupIns != before.NTupIns ||
		elapsed != time.Hour || duration != elapsed {
		t.Fatalf("published hour mutated: %d / %v became %d / %v",
			before.NTupIns, elapsed, after.NTupIns, duration)
	}
	newer := decisionSnapshot(t, pool, end, time.Hour, 6500, false)
	price := o.dayPrice(t.Context(), impactContext(newer), IndexSpec{}, plannerCosts{}, end)
	if math.Abs(price-325) > 1e-7 {
		t.Fatalf("new observation reused a different sample's price: %.3f", price)
	}
}

func TestImpactIntervalOpeningErrors(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	store := histstore.Resolve(pool)
	cutoff := end.Add(-priceSpan)
	storeDecisionOpening(t, pool, end)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s, err := readPriceOpening(ctx, store, cutoff)
	if !errors.Is(err, context.Canceled) || s != nil {
		t.Fatalf("canceled history returned an observation: %v, %v", s, err)
	}
	changeDecisionRows(t, pool, 1, `UPDATE sage.snapshots
		SET data=jsonb_set(data,'{relation_stats_epoch}',to_jsonb($1::timestamptz))
		WHERE category='system' AND collected_at < $2`,
		end.Add(-75*time.Hour), cutoff.Add(-30*time.Second))
	if got, err := readPriceOpening(t.Context(), store, cutoff); err != nil || got != nil {
		t.Fatalf("opening crossed an epoch: %+v, %v", got, err)
	}
}

// Absence of sampled statements alone says nothing about whether the
// database was idle. When neither source reports work, require a known
// database total of zero before counting that as an observed quiet hour.
func TestImpactIntervalUnknownActivity(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	snap := decisionSnapshot(t, pool, end, 26*time.Hour, 0, false)
	other := end.Add(-5 * time.Hour)
	changeDecisionRows(t, pool, 1,
		"DELETE FROM sage.query_rollup_hourly WHERE queryid=11 AND hour=$1", other)
	changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_coverage
		SET sampled_queryids=0, sampled_exec_ms=0, db_exec_ms=NULL WHERE hour=$1`, other)
	for _, dbTotal := range []int{0, 90000} {
		if dbTotal > 0 {
			changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_coverage
				SET db_exec_ms=$1 WHERE hour=$2`, dbTotal, other)
		}
		a := decisionAdmission(t, pool, snap)
		r := a.Rec
		if r.Validated || r.WhatIf == WhatIfVerified || r.Worth == nil || r.Worth.HoursSeen != 23 {
			t.Errorf("unobserved hour credited as idle with total case %d: %+v", dbTotal, r.Worth)
		}
	}
}

// sumIntervals also retains pairs whose counters never moved. An old,
// unchanged query ID alone does not establish that the database was idle.
func TestImpactIntervalUnchangedPairs(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	snap := decisionSnapshot(t, pool, end, 26*time.Hour, 0, false)
	other := end.Add(-5 * time.Hour)
	changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_hourly
		SET calls=0, exec_ms=0, rows=0, shared_blks_hit=0, shared_blks_read=0
		WHERE queryid=11 AND pairs=3 AND hour=$1`, other)
	changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_coverage
		SET sampled_exec_ms=0, db_exec_ms=5000 WHERE sampled_queryids=1 AND hour=$1`, other)
	missed := decisionAdmission(t, pool, snap).Rec
	if missed.Validated || missed.WhatIf == WhatIfVerified ||
		missed.Worth == nil || missed.Worth.HoursSeen != 23 {
		t.Errorf("unchanged pairs masked 5,000 ms of unmeasured work: %+v", missed.Worth)
	}
	changeDecisionRows(t, pool, 1, `UPDATE sage.query_rollup_coverage
		SET db_exec_ms=0 WHERE hour=$1`, other)
	quiet := decisionAdmission(t, pool, snap).Rec
	if !quiet.Validated || quiet.WhatIf != WhatIfVerified || quiet.Worth == nil ||
		quiet.Worth.HoursSeen != 24 || quiet.Worth.SavedMsPerDay != 276000 {
		t.Fatalf("lost quiet hour or changed the 23 active hours: %+v", quiet.Worth)
	}
}
