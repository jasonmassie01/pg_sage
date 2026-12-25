package upgradecheck

import (
	"context"
	"testing"
)

// Empty heaps can have TOAST indexes and reltuples=-1. The latter means
// unknown, including for partitioned parents with no storage of their own.
// Keep the query constant across the empty, loaded and measured states.
func TestPostUpgradeDB_RefreshOnlyMissingStatisticsOnPopulatedObjects(t *testing.T) {
	d := postUpgradeStore(t)
	d.exec(t, "CREATE TABLE public.documents (body text) WITH (autovacuum_enabled=false)",
		"CREATE TABLE public.events (k int) PARTITION BY LIST(k)",
		"CREATE TABLE public.leaf PARTITION OF public.events FOR VALUES IN (1) "+
			"WITH (autovacuum_enabled=false)")
	check := func(stage string, want bool) {
		t.Helper()
		tx, err := d.pool.Begin(d.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		tables, err := readLiveTables(d.ctx, tx, d.major)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, table := range tables {
			got[table.Name] = table.NeedsRefresh
		}
		for _, name := range []string{"public.documents", "public.events", "public.leaf"} {
			if refresh, seen := got[name]; !seen || refresh != want {
				t.Errorf("PG%d %s %s: refresh=%v seen=%v want %v", d.major, stage,
					name, refresh, seen, want)
			}
		}
	}
	check("empty", false)
	d.exec(t, "INSERT INTO public.documents VALUES ('example')",
		"INSERT INTO public.events VALUES (1)")
	check("loaded", d.major >= 18)
	d.exec(t, "ANALYZE public.documents", "ANALYZE public.leaf", "ANALYZE public.events")
	check("measured", false)
}
