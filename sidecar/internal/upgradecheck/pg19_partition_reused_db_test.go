package upgradecheck

import "testing"

// The same text column is both a plain key and a direct expression input.
// Counting its catalog edges tests whether excluding every simple key would
// lose a search result. Each database has its own read-only snapshots.
func TestPG19PartitionInputsReused(t *testing.T) {
	d := boundsTextSource(t)
	d.exec(t, `CREATE TABLE public.reused (id int, body text)
        PARTITION BY RANGE (body, (to_tsvector('simple', body) @@ 'coffee'::tsquery))`)
	const catalog = `SELECT count(*) FROM pg_catalog.pg_depend d
        WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.refclassid = d.classid
          AND d.objid = 'public.reused'::regclass AND d.refobjid = d.objid
          AND d.deptype = 'i' AND d.objsubid = 2 AND d.refobjsubid = 0`
	edges := countRows(t, d, catalog)
	t.Logf("PG%d reused text attribute has %d reverse internal dependencies", d.major, edges)
	c, b := truthTextBrief(t, d)
	if d.major == 14 {
		if c.Status != Pass || c.Total != 0 || c.Incomplete {
			t.Errorf("libc control has unexpected search reviews: %+v", c)
		}
		return
	}
	re := b.CollationReindex
	if c.Status != Warn || c.Total != 1 || !c.Incomplete || c.SQLState != "" ||
		re.ReviewTotal != 1 || len(re.Review) != 1 || re.Review[0].Name != "public.reused" ||
		re.Review[0].Kind != "partition key" || !re.InventoryComplete {
		t.Fatalf("PG%d with %d edges lost a reused expression input: %+v", d.major, edges, c)
	}
	requireRoutingAdvice(t, re.Review[0].Reason)
}
