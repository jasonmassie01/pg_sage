package upgradecheck

import "testing"

// No application inputs or shared writers. PostgreSQL validates every key at
// definition time. Each provider owns a database and isolated catalog snapshots.
// PG14 only supports libc. On PG19 proofInput supplies a previous major.
func TestPG19PartitionSearchInputs(t *testing.T) {
	libc := newDB(t, "")
	t.Run("libc", func(t *testing.T) { checkSearchProvider(t, libc, "c") })
	if libc.major >= 15 {
		t.Run("icu", func(t *testing.T) {
			d := newDB(t, "LOCALE_PROVIDER icu ICU_LOCALE 'und' LC_COLLATE 'C' LC_CTYPE 'C'")
			checkSearchProvider(t, d, "i")
		})
	}
	if libc.major >= 17 {
		t.Run("builtin", func(t *testing.T) {
			d := newDB(t, "LOCALE_PROVIDER builtin BUILTIN_LOCALE 'C'")
			checkSearchProvider(t, d, "b")
		})
	}
}

func seedSearchPartitions(t *testing.T, d liveDB) {
	t.Helper()
	d.exec(t,
		"CREATE DOMAIN public.document AS jsonb",
		"CREATE DOMAIN public.envelope AS public.document",
		"CREATE DOMAIN public.counter AS int",
		`CREATE TABLE public.by_config (cfg regconfig)
          PARTITION BY LIST ((to_tsvector(cfg, 'COFFEE'::text) @@ 'coffee'::tsquery))`,
		`CREATE TABLE public.by_document (doc public.document)
          PARTITION BY LIST ((to_tsvector('simple', doc::jsonb) @@ 'tea'::tsquery))`,
		`CREATE TABLE public.by_nested (doc public.envelope)
          PARTITION BY LIST ((to_tsvector('simple', doc::jsonb) @@ 'tea'::tsquery))`,
		`CREATE TABLE public.by_text (body text)
          PARTITION BY LIST ((to_tsvector('simple', body) @@ 'tea'::tsquery))`,
		`CREATE TABLE public.by_two (cfg regconfig, doc public.document)
          PARTITION BY LIST ((to_tsvector(cfg, doc::jsonb) @@ 'tea'::tsquery))`,
		"CREATE TABLE public.plain_key (doc public.document) PARTITION BY LIST (doc)",
		`CREATE TABLE public.mixed_key (id int, doc public.document)
          PARTITION BY RANGE (doc, (id + 1))`,
		`CREATE TABLE public.numeric_key (id public.counter, doc public.document, cfg regconfig)
          PARTITION BY LIST ((id + 1))`,
		`CREATE MATERIALIZED VIEW public.config_copy AS
          SELECT cfg FROM public.by_config WITH NO DATA`)
}

func checkSearchProvider(t *testing.T, d liveDB, provider string) {
	t.Helper()
	seedSearchPartitions(t, d)
	tx, in := proofInput(t, d)
	if in.src.locProvider != provider {
		t.Fatalf("expected provider %q, got %q", provider, in.src.locProvider)
	}
	for _, target := range []Target{
		{Major: 18, Method: PGUpgrade}, {Major: 19, Method: Logical},
		{Major: 19, Method: BlueGreen}, {Major: 20, Method: PGUpgrade},
	} {
		in.target = target
		c, err := checkCollations(d.ctx, tx, in)
		if err != nil || c.Status != Pass || c.Total != 0 || c.Incomplete || c.SQLState != "" {
			t.Errorf("unexpected search review for %+v: %+v %v", target, c, err)
		}
	}
	c, b := truthTextBrief(t, d)
	if provider == "c" {
		if c.Status != Pass || c.Total != 0 || c.Incomplete || b.CollationReindex.ReviewTotal != 0 {
			t.Errorf("unexpected libc review: %+v", c)
		}
		return
	}
	requireSearchParents(t, c, b)
}

func requireSearchParents(t *testing.T, c Check, b Brief) {
	t.Helper()
	want := []string{"public.by_config", "public.by_document", "public.by_nested",
		"public.by_text", "public.by_two"}
	re := b.CollationReindex
	n := len(want)
	if c.Status != Warn || !c.Incomplete || c.SQLState != "" || c.Total != n ||
		c.Totals["review"] != n || len(c.Rows) != n || re.ReviewTotal != n ||
		len(re.Review) != n || !re.InventoryComplete || len(re.Items) != 0 || re.StoredTotal != 0 {
		t.Fatalf("expected just the five search parents %v, got %+v and %+v", want, c, re)
	}
	step := stepIndex(t, b, "reindex_plan")
	if step.Owner != "operator" || b.Blockers.State != SectionUnknown {
		t.Errorf("review must require manual comparison: %+v %+v", step, b.Blockers)
	}
	requireRoutingAdvice(t, c.Reason)
	requireRoutingAdvice(t, step.Detail)
	for i, name := range want {
		row, item := c.Rows[i], re.Review[i]
		if row["kind"] != "review" || row["object_type"] != "partition key" ||
			row["name"] != name || item.Kind != "partition key" || item.Name != name {
			t.Errorf("expected parent %s, got %+v and %+v", name, row, item)
		}
		requireRoutingAdvice(t, item.Reason)
	}
}
