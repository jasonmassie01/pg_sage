package upgradecheck

import (
	"strings"
	"testing"
)

// The fixtures own separate snapshots and never evaluate an application
// expression during the review. PG14 is the libc control. PG19 supplies
// its own catalogs with the earlier source major supplied by truthTextBrief.
func TestPG19PartitionInputs(t *testing.T) {
	d := boundsTextSource(t)
	d.exec(t,
		`CREATE TABLE public.by_search (id int, body text)
          PARTITION BY LIST ((to_tsvector('simple', body) @@ 'coffee'::tsquery))`,
		"CREATE TABLE public.coffee PARTITION OF public.by_search FOR VALUES IN (true)",
		"CREATE TABLE public.others PARTITION OF public.by_search DEFAULT",
		`CREATE TABLE public.by_phrase (title text, body text)
          PARTITION BY LIST ((to_tsvector('simple', title || body) @@ 'tea'::tsquery))`,
		"CREATE TABLE public.plain_words (body text) PARTITION BY LIST (body)",
		"CREATE TABLE public.by_number (id int, body text) PARTITION BY RANGE ((id + 1))",
		`CREATE TABLE public.by_pair (id int, body text)
          PARTITION BY RANGE (body, (id + 1))`)
	edges := partitionInputEdges(t, d)
	checkPartitionMethods(t, d)
	c, b := truthTextBrief(t, d)
	re := b.CollationReindex
	if d.major == 14 {
		if c.Status != Pass || c.Total != 0 || c.Incomplete || re.ReviewTotal != 0 {
			t.Errorf("PG14 libc unexpectedly flagged text inputs: %+v", c)
		}
		return
	}
	if c.Status != Warn || !c.Incomplete || c.SQLState != "" || c.Total != 2 ||
		len(c.Rows) != 2 || c.Totals["review"] != 2 || re.ReviewTotal != 2 ||
		len(re.Review) != 2 || !re.InventoryComplete || len(re.Items) != 0 || re.StoredTotal != 0 {
		t.Fatalf("PG%d self-edges %s, expected two manual reviews: %+v %+v", d.major, edges, c, re)
	}
	checkPartitionInputBrief(t, c, b)
}

// Record both possible directions independently of how the reader finds
// the inputs. Attribute 1 is numeric on by_pair and attribute 2 is plain text.
func partitionInputEdges(t *testing.T, d liveDB) string {
	t.Helper()
	var keys, expressions int
	var edges string
	err := d.pool.QueryRow(d.ctx, `SELECT count(DISTINCT p.partrelid),
        count(DISTINCT p.partrelid) FILTER (WHERE p.partexprs IS NOT NULL),
        string_agg(format('%s[%s] %s>%s/%s', c.relname, p.partattrs,
          dep.objsubid, dep.refobjsubid, dep.deptype), ', '
          ORDER BY c.relname, dep.objsubid, dep.refobjsubid)
      FROM pg_catalog.pg_partitioned_table p
      JOIN pg_catalog.pg_class c ON c.oid = p.partrelid
      LEFT JOIN pg_catalog.pg_depend dep ON dep.objid = p.partrelid
        AND dep.refobjid = p.partrelid
        AND dep.classid = 'pg_catalog.pg_class'::regclass
        AND dep.refclassid = dep.classid
      WHERE c.relnamespace = 'public'::regnamespace`).Scan(&keys, &expressions, &edges)
	if err != nil || keys != 5 || expressions != 4 {
		t.Fatalf("parent catalog: %d keys, %d expressions, %v", keys, expressions, err)
	}
	t.Logf("PG%d partition attribute dependencies: %s", d.major, edges)
	return edges
}

func checkPartitionMethods(t *testing.T, d liveDB) {
	t.Helper()
	tx, in := proofInput(t, d)
	for _, method := range []string{Logical, BlueGreen} {
		in.target.Method = method
		c, err := checkCollations(d.ctx, tx, in)
		if err != nil || c.Status != Pass || c.Incomplete || c.Total != 0 ||
			strings.Contains(c.Reason, "pruning") {
			t.Errorf("unexpected partition review for %s: %+v %v", method, c, err)
		}
	}
}

func checkPartitionInputBrief(t *testing.T, c Check, b Brief) {
	t.Helper()
	step := stepIndex(t, b, "reindex_plan")
	if step.Owner != "operator" || b.Blockers.State != SectionUnknown {
		t.Errorf("missing manual comparison: %+v %+v", step, b.Blockers)
	}
	requireRoutingAdvice(t, c.Reason)
	requireRoutingAdvice(t, step.Detail)
	requireTextCaveat(t, b.CollationReindex.Reason)
	for i, want := range []string{"public.by_phrase", "public.by_search"} {
		row, item := c.Rows[i], b.CollationReindex.Review[i]
		if row["name"] != want || row["kind"] != "review" ||
			row["object_type"] != "partition key" || item.Name != want ||
			item.Kind != "partition key" || !strings.Contains(step.Detail, want) {
			t.Errorf("expected parent %s: %+v %+v %+v", want, row, item, step)
		}
		requireRoutingAdvice(t, item.Reason)
	}
}
