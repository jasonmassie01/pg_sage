package upgradecheck

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Each case owns a database. Only the fixture changes it. The reads use
// separate snapshots with the standard timeout. PG19 is a catalog control.
// No shared state or concurrent writer. PostgreSQL owns snapshot consistency.
func partitionTextSource(t *testing.T) liveDB {
	t.Helper()
	d := newDB(t, "")
	d.exec(t, "CREATE SCHEMA codes", "CREATE EXTENSION fuzzystrmatch WITH SCHEMA codes",
		"CREATE TABLE public.people (id int, w text)",
		`CREATE FUNCTION public.soundex(text) RETURNS text
          LANGUAGE sql IMMUTABLE AS 'SELECT $1'`,
		"CREATE TABLE public.plain (w text) PARTITION BY LIST (w)",
		"CREATE TABLE public.local_key (w text) PARTITION BY LIST (public.soundex(w))",
		"CREATE TABLE public.other_key (w text) PARTITION BY LIST (codes.dmetaphone(w))",
		"CREATE VIEW public.local_codes AS SELECT public.soundex(w) FROM public.people",
		"CREATE MATERIALIZED VIEW public.local_cache AS SELECT * FROM public.local_codes",
		"CREATE VIEW public.unused AS SELECT codes.soundex(w) FROM public.people")
	return d
}

const routedWords = `CREATE TABLE public.routed (w text)
    PARTITION BY LIST (codes.soundex(w))`

func requireTextCaveat(t *testing.T, message string) {
	t.Helper()
	for _, phrase := range []string{"indirect", "application-maintained"} {
		if strings.Count(strings.ToLower(message), phrase) != 1 {
			t.Errorf("need one clear %q warning in %q", phrase, message)
		}
	}
}

func requireRoutingAdvice(t *testing.T, message string) {
	t.Helper()
	for _, phrase := range []string{"pruning on and off", "rout", "before cutover"} {
		if !strings.Contains(strings.ToLower(message), phrase) {
			t.Errorf("missing %q from partition instructions %q", phrase, message)
		}
	}
}

// This advice is delivered after the major-version change.
func requireCurrentRouting(t *testing.T, message string) {
	t.Helper()
	lower := strings.ToLower(message)
	if !strings.Contains(lower, "pruning on and off") || !strings.Contains(lower, "routing") ||
		strings.Contains(lower, "before cutover") {
		t.Errorf("need routing checks applicable after cutover: %q", message)
	}
}

func TestPG19PartitionTextKey(t *testing.T) {
	d := partitionTextSource(t)
	d.exec(t, routedWords,
		"CREATE TABLE public.fallback PARTITION OF public.routed DEFAULT",
		`CREATE TABLE public.combined (w text)
          PARTITION BY RANGE (codes.metaphone(w, 4), codes.difference(w, 'Anne'))`)
	c, b := truthTextBrief(t, d)
	re := b.CollationReindex
	if c.Status != Warn || !c.Incomplete || c.Total != 2 || len(c.Rows) != 2 ||
		c.Totals["review"] != 2 || c.SQLState != "" || re.ReviewTotal != 2 ||
		len(re.Review) != 2 || !re.InventoryComplete || len(re.Items) != 0 ||
		re.StoredTotal != 0 || b.Blockers.State != SectionUnknown {
		t.Fatalf("expected two parents and no repair on PG%d: %+v %+v", d.major, c, re)
	}
	step := stepIndex(t, b, "reindex_plan")
	for i, name := range []string{"public.combined", "public.routed"} {
		item, row := re.Review[i], c.Rows[i]
		if row["name"] != name || row["kind"] != "review" ||
			row["object_type"] != "partition key" || item.Name != name ||
			item.Kind != "partition key" || !strings.Contains(step.Detail, name) ||
			step.Owner != "operator" || strings.Contains(item.Reason, "REINDEX") {
			t.Errorf("wrong manual review: %+v %+v %+v", row, item, step)
		}
		requireRoutingAdvice(t, item.Reason)
	}
	requireRoutingAdvice(t, c.Reason)
	requireRoutingAdvice(t, step.Detail)
	requireTextCaveat(t, re.Reason)
	verifySavedTextHandoff(t, d, b, "public.routed", "public.combined", "pruning",
		"application-maintained")
}

func TestPG19PartitionTextViews(t *testing.T) {
	d := partitionTextSource(t)
	d.exec(t,
		`CREATE VIEW public.live_codes AS
          SELECT id, codes.soundex(w) AS code FROM public.people`,
		"CREATE VIEW public.layer AS SELECT id, code FROM public.live_codes",
		"CREATE MATERIALIZED VIEW public.cached AS SELECT * FROM public.layer",
		`CREATE MATERIALIZED VIEW codes.cached AS
          SELECT a.id, a.code, b.code AS other, codes.soundex(a.code) AS direct
          FROM public.layer a JOIN public.live_codes b USING (id)`,
		"CREATE VIEW public.next_layer AS SELECT code FROM public.cached",
		"CREATE MATERIALIZED VIEW public.summary AS SELECT * FROM public.next_layer")
	c, b := truthTextBrief(t, d)
	re := parseTextReviews(t, b)
	if c.Status != Warn || c.Total != 3 || c.Totals["review"] != 3 || !c.Incomplete ||
		re.Count != 3 || len(re.Review) != 3 || !b.CollationReindex.InventoryComplete {
		t.Fatalf("expected three distinct cached results: %+v %+v", c, re)
	}
	for i, name := range []string{"codes.cached", "public.cached", "public.summary"} {
		item := re.Review[i]
		if item.Name != name || item.Kind != "materialized view" ||
			!strings.Contains(item.Reason, "defining query") ||
			strings.Contains(item.Reason, "pruning") {
			t.Errorf("expected a stored-row comparison for %s: %+v", name, item)
		}
	}
	if strings.Contains(c.Reason, "pruning") {
		t.Errorf("no partition key uses the extension on this path: %s", c.Reason)
	}
	verifySavedTextHandoff(t, d, b, "public.cached", "codes.cached", "public.summary",
		"defining query", "application-maintained")
}

func TestPG19PartitionTextCycle(t *testing.T) {
	d := partitionTextSource(t)
	// After replacement the ordinary views form a cycle. Never evaluate it.
	d.exec(t, "CREATE VIEW public.head AS SELECT codes.soundex(w) AS code FROM public.people",
		"CREATE VIEW public.tail AS SELECT code FROM public.head",
		"CREATE MATERIALIZED VIEW public.cycle_copy AS SELECT * FROM public.tail WITH NO DATA",
		`CREATE OR REPLACE VIEW public.head AS SELECT codes.soundex(w) AS code
          FROM public.people UNION ALL SELECT code FROM public.tail`)
	tx, in := proofInput(t, d)
	c, err := checkCollations(d.ctx, tx, in)
	if err != nil || c.Status != Warn || c.SQLState != "" || c.Total != 1 ||
		len(c.Rows) != 1 || c.Rows[0]["name"] != "public.cycle_copy" ||
		c.Rows[0]["object_type"] != "materialized view" {
		t.Fatalf("cycle must terminate with a single review: %+v %v", c, err)
	}
}

func TestPG19PartitionTextScope(t *testing.T) {
	d := partitionTextSource(t)
	c, b := truthTextBrief(t, d)
	re := b.CollationReindex
	if c.Status != Pass || c.Incomplete || c.Total != 0 || len(c.Rows) != 0 ||
		!re.InventoryComplete || re.ReviewTotal != 0 || len(re.Items) != 0 {
		t.Fatalf("unrelated names and plain keys are clean on libc: %+v %+v", c, re)
	}
	step := stepIndex(t, b, "reindex_plan")
	if step.Owner != "operator" {
		t.Errorf("assign out-of-catalog checks to the operator: %+v", step)
	}
	requireTextCaveat(t, c.Reason)
	requireTextCaveat(t, re.Reason)
	requireTextCaveat(t, step.Detail)
	verifySavedTextHandoff(t, d, b, "indirect", "application-maintained")
}

func TestPG19PartitionTextMixed(t *testing.T) {
	d := partitionTextSource(t)
	d.exec(t, "CREATE INDEX code_idx ON public.people (codes.soundex(w))")
	c, b := truthTextBrief(t, d)
	re := b.CollationReindex
	if c.Status != Warn || c.Total != 1 || c.Incomplete || !re.InventoryComplete ||
		re.ReviewTotal != 0 || len(re.Items) != 1 || re.Items[0].Action != verifyTextIndex {
		t.Fatalf("unexpected index-only evidence: %+v %+v", c, re)
	}
	requireTextCaveat(t, c.Reason)
	requireTextCaveat(t, re.Reason)
	requireTextCaveat(t, stepIndex(t, b, "reindex_plan").Detail)
	d.exec(t, routedWords, "CREATE MATERIALIZED VIEW public.snapshot AS SELECT * FROM public.unused")
	c, b = truthTextBrief(t, d)
	re = b.CollationReindex
	if c.Status != Warn || c.Total != 3 || !c.Incomplete || !re.InventoryComplete ||
		re.ReviewTotal != 2 || len(re.Items) != 1 || re.Items[0].Action != verifyTextIndex {
		t.Fatalf("lost mixed evidence: %+v %+v", c, re)
	}
	requireTextCaveat(t, c.Reason)
	requireTextCaveat(t, re.Reason)
	requireTextCaveat(t, stepIndex(t, b, "reindex_plan").Detail)
	in := postUpgradeInput{Change: VersionChange{Old: b.Source.VersionNum, New: 190000},
		Brief: &b, LiveText: &re}
	draft := buildPostUpgrade(in)
	advice := strings.Join(draft.Operator, " ")
	if len(draft.Plan.Steps) != 0 || strings.Count(advice, "public.routed") != 1 ||
		strings.Count(advice, "public.snapshot") != 1 || !strings.Contains(advice, "defining query") {
		t.Errorf("no duplicated reviews or SQL on repeated evidence: %+v", draft)
	}
	requireTextCaveat(t, advice)
	requireCurrentRouting(t, advice)
}

func TestPG19PartitionTextGap(t *testing.T) {
	d := partitionTextSource(t)
	d.exec(t, routedWords)
	tx, in := proofInput(t, d)
	lost := expectPartial(t, d, tx, in, check{"U5", "Text", checkCollations},
		"pg_catalog.pg_partitioned_table", Unknown)
	re := reindexSection(truthReport(lost, PGUpgrade), briefFacts{})
	if !lost.Incomplete || !lost.inventoryGap || lost.Total != 0 ||
		!strings.Contains(lost.Reason, "review") || re.InventoryComplete ||
		re.State != SectionUnknown || re.SQLState != "42P01" || !re.needsOperator() {
		t.Errorf("missing catalog treated as a clean scan: %+v %+v", lost, re)
	}
	recovered, err := checkCollations(d.ctx, tx, in)
	if err != nil || recovered.Status != Warn || recovered.Total != 1 ||
		recovered.SQLState != "" || recovered.inventoryGap {
		t.Errorf("retry lost confirmed key: %+v %v", recovered, err)
	}
}

func TestPG19PartitionTextBoundaries(t *testing.T) {
	d := partitionTextSource(t)
	d.exec(t, routedWords, "CREATE MATERIALIZED VIEW public.snapshot AS SELECT * FROM public.unused")
	tx, in := proofInput(t, d)
	for _, target := range []Target{
		{Major: 18}, {Major: 19, Method: Logical}, {Major: 19, Method: BlueGreen},
	} {
		in.target = target
		c, err := checkCollations(d.ctx, tx, in)
		if err != nil || c.Status != Pass || c.Total != 0 || c.Incomplete ||
			strings.Contains(c.Reason, "pruning") || strings.Contains(c.Reason, "indirect") {
			t.Errorf("unexpected libc review for %+v: %+v %v", target, c, err)
		}
	}
	in.src.major = 19
	for _, old := range []int{140025, 150001, 160001, 170012, 180007, 190000} {
		re, err := destinationText(d.ctx, tx, in.src, VersionChange{Old: old, New: 190000})
		if old == 190000 {
			if err != nil || re != nil {
				t.Errorf("unexpected review on same major: %+v %v", re, err)
			}
			continue
		}
		if err != nil || re == nil || !re.InventoryComplete || re.ReviewTotal != 2 ||
			len(re.Review) != 2 || re.Review[0].Name != "public.routed" ||
			re.Review[1].Name != "public.snapshot" {
			t.Errorf("destination catalog from %d: %+v %v", old, re, err)
		}
	}
}

func TestPG19PartitionTextCap(t *testing.T) {
	d := partitionTextSource(t)
	d.exec(t, routedWords)
	for i := 0; i < MaxRows; i++ {
		name := pgx.Identifier{"public", fmt.Sprintf("cached_%02d", i)}.Sanitize()
		d.exec(t, "CREATE MATERIALIZED VIEW "+name+" AS SELECT * FROM public.unused WITH NO DATA")
	}
	c, b := truthTextBrief(t, d)
	re := b.CollationReindex
	step := stepIndex(t, b, "reindex_plan")
	if c.Status != Warn || !c.Incomplete || c.Total != MaxRows+1 || len(c.Rows) != MaxRows ||
		re.ReviewTotal != MaxRows+1 || len(re.Review) != MaxRows || re.InventoryComplete ||
		!strings.Contains(step.Detail, fmt.Sprint(MaxRows+1)) || step.Owner != "operator" {
		t.Fatalf("unexpected cap: U5 %d/%d, brief %d/%d, step %+v",
			len(c.Rows), c.Total, len(re.Review), re.ReviewTotal, step)
	}
	// A long list of cached views must not hide the routing check.
	requireRoutingAdvice(t, step.Detail)
	requireTextCaveat(t, step.Detail)
}

func TestPG19PartitionTextProvider(t *testing.T) {
	d := boundsTextSource(t)
	d.exec(t, "CREATE EXTENSION fuzzystrmatch",
		"CREATE TABLE public.codes (w text) PARTITION BY LIST (dmetaphone(w))",
		"CREATE VIEW public.input_codes AS SELECT soundex(body) AS code FROM public.docs",
		"CREATE MATERIALIZED VIEW public.results AS SELECT * FROM public.input_codes")
	c, b := truthTextBrief(t, d)
	re := b.CollationReindex
	want := 2
	if d.major < 15 {
		want = 1 // PG14 supports only libc. Double Metaphone follows the provider.
	}
	if c.Status != Warn || c.Total != want || re.ReviewTotal != want ||
		len(re.Review) != want || re.Review[want-1].Name != "public.results" ||
		(want == 2 && re.Review[0].Name != "public.codes") {
		t.Fatalf("wrong provider boundary or double-counted cache: %+v %+v", c, re)
	}
	requireTextCaveat(t, re.Reason)
}
