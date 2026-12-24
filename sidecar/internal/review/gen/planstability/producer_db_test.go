//go:build integration

package planstability

import (
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
	"testing"
)

// Cases share no mutable inputs. Concurrent consumers exercise the same immutable renderers.

func TestProducerRefreshAndRecoverStatistics(t *testing.T) {
	db := proof.Fixture(t, `CREATE TABLE public.users(deleted_at timestamptz);
 INSERT INTO public.users SELECT now() FROM generate_series(1,500);
 CREATE TABLE public.addresses(city text,zip text)`)
	src := source(map[string]TableFacts{"public.users": clerkUsers()})
	cs, _ := generate(t, src, packOf(t, []query{clerkQuery()}, clerkStats(), nil))
	if len(cs) != 2 || cs[1].Target != "public.users" {
		t.Fatalf("expected target then one table refresh %+v", cs)
	}
	for _, c := range cs {
		proof.Check(t, c.ActionType, c.ForwardSQL, c.RollbackSQL)
	}
	ctx := t.Context()
	for i, sql := range []string{cs[0].ForwardSQL, cs[1].ForwardSQL, cs[0].RollbackSQL} {
		if _, err := db.Exec(ctx, sql); err != nil {
			t.Fatalf("statement %d: %v", i, err)
		}
		var target int
		var measured bool
		err := db.QueryRow(ctx, `SELECT coalesce(attstattarget,-1),EXISTS(
 SELECT FROM pg_stats WHERE schemaname='public' AND tablename='users' AND attname='deleted_at')
 FROM pg_attribute WHERE attrelid='public.users'::regclass AND attname='deleted_at'`).
			Scan(&target, &measured)
		if err != nil || target != []int{1000, 1000, -1}[i] || measured != (i > 0) {
			t.Fatalf("stage %d target=%d measured=%v err=%v", i, target, measured, err)
		}
	}
	src = source(map[string]TableFacts{"public.addresses": addresses()})
	p := packOf(t, []query{addrQuery()}, addrStats(), []workpack.PlanFact{scanPlan(10, 5000)})
	extra, _ := generate(t, src, p)
	stats := byAction(extra, "create_statistics")
	if len(stats) != 1 {
		t.Fatal(stats)
	}
	c := stats[0]
	proof.Check(t, c.ActionType, c.ForwardSQL, c.RollbackSQL)
	proof.RoundTrip(t, db, c.ForwardSQL, c.RollbackSQL,
		`SELECT EXISTS(SELECT FROM pg_statistic_ext WHERE stxrelid='public.addresses'::regclass)`)
}
