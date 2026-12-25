package workpack

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

func bindSnapshotIDs(t *testing.T, p *histfixture.Pair) {
	t.Helper()
	var ids string
	err := p.Monitored.QueryRow(context.Background(), `SELECT jsonb_object_agg(relname,oid::int8)::text
 FROM pg_class WHERE relkind IN ('i','r') AND relnamespace='public'::regnamespace`).Scan(&ids)
	if err != nil {
		t.Fatal(err)
	}
	execHist(t, p.Monitored, `UPDATE sage.snapshots s SET data=(
  SELECT jsonb_agg(e || jsonb_build_object('indexrelid',$1::jsonb->(e->>'indexrelname')))
  FROM jsonb_array_elements(s.data) e) WHERE {db:s} AND s.category='indexes'`, ids)
	execHist(t, p.Monitored, `UPDATE sage.snapshots s SET data=(
  SELECT jsonb_agg(e || jsonb_build_object('relid',$1::jsonb->(e->>'relname')))
  FROM jsonb_array_elements(s.data) e) WHERE {db:s} AND s.category='tables'`, ids)
}

// Rebuilding with the same name and definition must break continuity.
func TestIndexHistoryRecreated(t *testing.T) {
	p := histfixture.NewPair(t)
	clearPacks(t, p)
	seedCatalog(t, p)
	seedFixture(t, p.Monitored)
	seedMaintenance(t, p.Monitored)
	bindSnapshotIDs(t, p)
	ctx := context.Background()
	if _, err := p.Monitored.Exec(ctx, `DROP INDEX public.orders_c;
  CREATE INDEX orders_c ON public.orders(c)`); err != nil {
		t.Fatal(err)
	}
	pack, err := Build(ctx, p.Monitored, sectionRequest())
	if err != nil {
		t.Fatal(err)
	}
	var ix Indexes
	decodeSection(t, pack, fileIndexes, &ix)
	if got := indexByName(t, ix, "orders_c"); got.Scans != valueUnknown || got.History != nil {
		t.Fatalf("recreated index inherited evidence: %+v", got)
	}
	if got := indexByName(t, ix, "orders_c_dup"); got.History == nil ||
		got.History.Covers(28) || got.History.MaxGapSeconds < 86400 {
		t.Fatalf("sparse history accepted or missing: %+v", got)
	}
}
