//go:build integration

package detectfixture

import "testing"

// This tests the real, private fixture before either detector runs. The SQL
// deliberately leaves one table unanalyzed. A missing estimate is not a
// negative control. Cross-database isolation is checked by the sibling test.
func TestCatalogCountsReady(t *testing.T) {
	db, _ := Plant(t)
	const read = `SELECT c.reltuples, c.relpages, pg_stat_get_live_tuples(c.oid),
        pg_stat_get_mod_since_analyze(c.oid),
        (SELECT count(*) FROM public.nostats),
        EXISTS (SELECT 1 FROM pg_stats WHERE schemaname='public' AND tablename='nostats')
        FROM pg_class c WHERE c.oid='public.nostats'::regclass`
	var catalog float64
	var pages, live, modified, actual int64
	var analyzed bool
	err := db.QueryRow(t.Context(), read).Scan(&catalog, &pages, &live, &modified, &actual, &analyzed)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("rows=%d catalog=%.0f pages=%d live=%d modified=%d stats=%t",
		actual, catalog, pages, live, modified, analyzed)
	if actual != 20000 || analyzed || max(int64(catalog), live) < 10000 {
		t.Fatalf("invalid initial table evidence for the cleanup and statistics rules")
	}
}
