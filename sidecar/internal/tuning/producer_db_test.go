//go:build integration

package tuning

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/executor"
	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
)

// Seed real objects matching the deterministic catalog snapshot. This is a
// contract for generated SQL, not a claim about workload cost or HypoPG.
// Every fixture uses a private database, with no shared settings changed.
const producerOrders = `CREATE TABLE public.orders(
 customer_id int, status text, created_at timestamptz, ref int UNIQUE);
 CREATE INDEX orders_customer_idx ON public.orders (customer_id);
 CREATE INDEX orders_customer_status_idx ON public.orders (customer_id,status);
 CREATE INDEX orders_status_idx ON public.orders (status);
 INSERT INTO public.orders SELECT i,'open',now(),i FROM generate_series(1,20)i`

func admittedStatement(t *testing.T, kind string, j Judged) analyzer.Finding {
	t.Helper()
	if j.Verdict != VerdictAdmitted || j.Finding == nil {
		t.Fatalf("unadmitted %s %+v", kind, j)
	}
	f := *j.Finding
	proof.Check(t, kind, f.RecommendedSQL, f.RollbackSQL)
	return f
}

func TestProducerTuningSingleChanges(t *testing.T) {
	db := proof.Fixture(t, producerOrders)
	for _, tc := range []struct {
		kind string
		p    Proposal
		read string
	}{
		{"set_table_autovacuum", relProposal("autovacuum_vacuum_scale_factor", "0.02", -40),
			`SELECT COALESCE('autovacuum_vacuum_scale_factor=0.02'=ANY(reloptions),false)
 FROM pg_class WHERE oid='public.orders'::regclass`},
		{"alter_table", relProposal("fillfactor", "90", 10),
			`SELECT COALESCE('fillfactor=90'=ANY(reloptions),false)
 FROM pg_class WHERE oid='public.orders'::regclass`},
		{"create_statistics", statsProposal([]string{"customer_id", "status"}, []string{"dependencies"}),
			`SELECT EXISTS (SELECT FROM pg_statistic_ext WHERE stxrelid='public.orders'::regclass
 AND stxkeys='1 2'::int2vector AND 'f'=ANY(stxkind))`},
		{"drop_unused_index", dropProposal("public.orders_customer_idx"),
			`SELECT to_regclass('public.orders_customer_idx') IS NULL
 AND to_regclass('public.orders_customer_status_idx') IS NOT NULL`},
	} {
		f := admittedStatement(t, tc.kind, judgeOne(t, newHarness(t), nil, tc.p))
		proof.RoundTrip(t, db, f.RecommendedSQL, f.RollbackSQL, tc.read)
	}
}

func TestProducerTuningReplaceBothIdentities(t *testing.T) {
	db := proof.Fixture(t, producerOrders)
	h, cur := replaceSetup(t)
	var oid uint32
	err := db.QueryRow(t.Context(), "SELECT 'public.orders_status_idx'::regclass::oid").Scan(&oid)
	if err != nil || oid == 0 {
		t.Fatalf("old oid %d %v", oid, err)
	}
	for i, x := range cur.Indexes {
		if x.IndexRelName == "orders_status_idx" {
			cur.Indexes[i].IndexRelID = oid
		}
	}
	f := admittedStatement(t, executor.ActionTypeReplaceIndex, judgeOn(t, h, cur, indexProposal(statusWide)))
	plan, err := executor.ParseIndexReplace(f.RecommendedSQL, f.RollbackSQL)
	if err != nil {
		t.Fatal(err)
	}
	if plan.OldIndex != "public.orders_status_idx" || plan.NewIndex != "public.orders_s_c" {
		t.Fatalf("target changed %+v", plan)
	}
	for i, s := range []string{plan.CreateSQL, plan.DropSQL, plan.RecreateSQL, plan.DropNewSQL} {
		if _, err := db.Exec(t.Context(), s); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		var oldOK, newOK bool
		err := db.QueryRow(t.Context(), `SELECT
 EXISTS(SELECT FROM pg_index WHERE indexrelid=to_regclass('public.orders_status_idx')
 AND indkey='2'::int2vector AND indisvalid),
 EXISTS(SELECT FROM pg_index WHERE indexrelid=to_regclass('public.orders_s_c')
 AND indkey='2 3'::int2vector AND indisvalid)`).Scan(&oldOK, &newOK)
		if err != nil || oldOK != (i != 1) || newOK != (i != 3) {
			t.Fatalf("step %d old %v new %v err %v", i, oldOK, newOK, err)
		}
	}
}
