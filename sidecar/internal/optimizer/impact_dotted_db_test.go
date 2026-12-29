package optimizer

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
)

// The same raw string, sales.eu.orders, names two different real parents.
// Use different child queries and modeled work over the same elapsed hour.
func TestImpactIntervalDottedParents(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	s := dottedOpening(t, pool, end)
	persistGroupOpening(t, pool, s, end)
	recent := nextPriceSample(s, end.Add(-time.Hour))
	recent.ObserveRelations(nil)
	live := nextPriceSample(recent, end)
	live.Tables[1].NTupIns += 1000
	live.Tables[3].NTupIns += 4000000
	for _, i := range []int{1, 3} {
		live.Tables[i].SeqScan += 900
		live.Tables[i].SeqTupRead += 45000000
	}
	live.Queries = []collector.QueryStats{
		{QueryID: 411, Query: "SELECT id FROM public.a WHERE id=$1", Calls: 40,
			MeanExecTime: 10, TotalExecTime: 400},
		{QueryID: 412, Query: "SELECT max(id) FROM public.b WHERE id<$1", Calls: 50,
			MeanExecTime: 20, TotalExecTime: 1000},
	}
	live.ObserveRelations(recent)
	o := pairedDecisionOptimizer(pool, 411)
	spec := IndexSpec{Name: "by_id", Keys: "id", Method: "btree"}
	for _, want := range []struct {
		name, leaf  string
		id, inserts int64
		price       float64
	}{
		{`"sales.eu".orders`, "a", 411, 1000, 50},
		{`sales."eu.orders"`, "b", 412, 4000000, 200000},
	} {
		tc, ok, err := o.TableContext(t.Context(), live, want.name)
		if err != nil || !ok || !tc.IsPartitioned || !tc.WriteRateKnown {
			t.Fatalf("missing context for %s: %v", want.name, err)
		}
		if len(tc.Queries) != 1 || tc.Queries[0].QueryID != want.id ||
			len(tc.PartitionChildren) != 1 || tc.PartitionChildren[0] != "public."+want.leaf ||
			tc.inserts != want.inserts || tc.writeDays != 1.0/24 {
			t.Errorf("%s got leaves %v, queries %v, %d writes over %g days",
				want.name, tc.PartitionChildren, tc.Queries, tc.inserts, tc.writeDays)
		}
		checkDottedPrice(t, o, live, tc, spec, end, want.leaf, want.price)
	}
}

func checkDottedPrice(t *testing.T, o *Optimizer, live *collector.Snapshot,
	tc TableContext, spec IndexSpec, end time.Time, leaf string, want float64) {
	t.Helper()
	got := o.dayPrice(t.Context(), tc, spec, plannerCosts{}, end)
	if math.IsNaN(got) || math.Abs(got-want) > 1e-7 {
		t.Errorf("daily price for %q.%q: %g, want %g", tc.Schema, tc.Table, got, want)
	}
	plan := PartitionPlan(live, tc.Schema, tc.Table, spec)
	if len(plan) != 3 || !strings.Contains(plan[1], `"public"."`+leaf+`"`) {
		t.Errorf("expected a single plan for public.%s, got %v", leaf, plan)
	}
}

func dottedOpening(t *testing.T, pool *pgxpool.Pool, end time.Time) *collector.Snapshot {
	t.Helper()
	priceFixtureSQL(t, pool, `CREATE SCHEMA "sales.eu";
		CREATE SCHEMA sales;
		CREATE TABLE "sales.eu".orders (id int) PARTITION BY RANGE(id);
		CREATE TABLE public.a PARTITION OF "sales.eu".orders DEFAULT;
		CREATE TABLE sales."eu.orders" (id int) PARTITION BY RANGE(id);
		CREATE TABLE public.b PARTITION OF sales."eu.orders" DEFAULT;
		INSERT INTO public.a VALUES (1); INSERT INTO public.b VALUES (2);
		ANALYZE public.a; ANALYZE public.b`)
	s := &collector.Snapshot{CollectedAt: end.Add(-priceSpan - time.Second)}
	for _, row := range [][3]string{{"sales.eu", "orders", "a"}, {"sales", "eu.orders", "b"}} {
		p := collector.TableStats{SchemaName: row[0], RelName: row[1], Relkind: "p"}
		var member uint32
		err := pool.QueryRow(t.Context(), `SELECT c.oid,i.inhrelid FROM pg_class c
			JOIN pg_namespace n ON n.oid=c.relnamespace
			JOIN pg_inherits i ON i.inhparent=c.oid WHERE n.nspname=$1 AND c.relname=$2`,
			row[0], row[1]).Scan(&p.RelID, &member)
		leaf := fixtureCounters(t, pool, "public", row[2]).Tables[0]
		if err != nil || p.RelID == 0 || member != leaf.RelID {
			t.Fatalf("unexpected physical membership %v: %d, %v", row, member, err)
		}
		s.Tables = append(s.Tables, p, leaf)
		s.Partitions = append(s.Partitions, collector.PartitionInfo{
			ParentSchema: row[0], ParentTable: row[1], ChildSchema: "public", ChildTable: row[2]})
	}
	return s
}

// The leaves are valid PostgreSQL relations and have distinct query
// activity and credible individual prices. A flat plan still requires a
// child key with just one separator, so never price or plan either group.
func TestImpactIntervalDottedLeaves(t *testing.T) {
	pool := floorDatabase(t, false)
	end := time.Now().UTC().Truncate(time.Hour)
	first := dottedLeaves(t, pool, end)
	first.ObserveRelations(nil)
	live := nextPriceSample(first, end)
	live.Tables[1].NTupIns += 1000
	live.Tables[3].NTupIns += 4000000
	live.Queries = []collector.QueryStats{
		{QueryID: 511, Query: `SELECT id FROM "sales.eu".a WHERE id=$1`,
			Calls: 40, MeanExecTime: 10, TotalExecTime: 400},
		{QueryID: 512, Query: `SELECT max(id) FROM sales."eu.a" WHERE id<$1`,
			Calls: 50, MeanExecTime: 20, TotalExecTime: 1000},
	}
	live.ObserveRelations(first)
	o := floorOptimizer(pool)
	spec := IndexSpec{Name: "by_id", Keys: "id", Method: "btree"}
	for i, want := range []struct {
		name, child string
		query       int64
		price       float64
	}{
		{"one", `"sales.eu"."a"`, 511, 50},
		{"two", `"sales"."eu.a"`, 512, 200000},
	} {
		leaf := baseContext(live, live.Tables[2*i+1], nil, false)
		cost := o.dayPrice(t.Context(), leaf, spec, plannerCosts{}, end)
		if !leaf.WriteRateKnown || cost != want.price {
			t.Fatalf("individual leaf %s needs a measurable %g ms, got %g", want.child, want.price, cost)
		}
		tc, ok, err := o.TableContext(t.Context(), live, "public."+want.name)
		if err != nil || !ok || !tc.IsPartitioned || tc.NestedPartitions ||
			len(tc.PartitionChildren) != 1 || tc.PartitionChildren[0] != want.child ||
			len(tc.Queries) != 1 || tc.Queries[0].QueryID != want.query {
			t.Fatalf("parent %s: children %v, queries %v, %v", want.name, tc.PartitionChildren,
				tc.Queries, err)
		}
		price := o.dayPrice(t.Context(), tc, spec, plannerCosts{}, end)
		plan := PartitionPlan(live, "public", want.name, spec)
		if tc.WriteRateKnown || tc.writeDays != 0 || price != -1 || plan != nil {
			t.Errorf("group with %s got price %g or plan %v", want.child, price, plan)
		}
	}
}

func dottedLeaves(t *testing.T, pool *pgxpool.Pool, end time.Time) *collector.Snapshot {
	t.Helper()
	priceFixtureSQL(t, pool, `CREATE SCHEMA "sales.eu";
		CREATE SCHEMA sales;
		CREATE TABLE public.one (id int) PARTITION BY RANGE(id);
		CREATE TABLE public.two (id int) PARTITION BY RANGE(id);
		CREATE TABLE "sales.eu".a PARTITION OF public.one DEFAULT;
		CREATE TABLE sales."eu.a" PARTITION OF public.two DEFAULT;
		INSERT INTO public.one VALUES (1); INSERT INTO public.two VALUES (2);
		ANALYZE "sales.eu".a; ANALYZE sales."eu.a"`)
	s := &collector.Snapshot{CollectedAt: end.Add(-priceSpan),
		System: collector.SystemStats{RelationStatsEpoch: end.Add(-72 * time.Hour)}}
	for _, row := range [][3]string{{"one", "sales.eu", "a"}, {"two", "sales", "eu.a"}} {
		leaf := fixtureCounters(t, pool, row[1], row[2]).Tables[0]
		parent := collector.TableStats{SchemaName: "public", RelName: row[0], Relkind: "p"}
		err := pool.QueryRow(t.Context(), `SELECT i.inhparent FROM pg_inherits i
			JOIN pg_class c ON i.inhparent=c.oid WHERE i.inhrelid=$1 AND c.relname=$2`,
			leaf.RelID, row[0]).Scan(&parent.RelID)
		if err != nil || parent.RelID == 0 {
			t.Fatalf("missing parent for %v: %v", row, err)
		}
		s.Tables = append(s.Tables, parent, leaf)
		s.Partitions = append(s.Partitions, collector.PartitionInfo{
			ParentSchema: "public", ParentTable: row[0], ChildSchema: row[1], ChildTable: row[2]})
	}
	return s
}
