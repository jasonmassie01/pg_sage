package upgradecheck

import (
	"slices"
	"strings"
	"testing"
)

// These checks are read-only. Each test owns a separate database and snapshot.
// The physical copy test supplies data comparisons, including a LATIN1 database.
func libcSoundex(t *testing.T) liveDB {
	t.Helper()
	d := ftsFixture(t, "")
	d.exec(t, "CREATE EXTENSION fuzzystrmatch",
		"CREATE SCHEMA custom",
		"CREATE FUNCTION custom.soundex(text) RETURNS text LANGUAGE sql IMMUTABLE AS 'SELECT $1'",
		"CREATE INDEX local_copy ON public.docs(custom.soundex(body))",
		"CREATE INDEX provider_only ON public.docs(dmetaphone_alt(body))",
		"CREATE INDEX computed ON public.docs(soundex(body))",
		"CREATE INDEX restricted ON public.docs(id) WHERE difference(body,'Anne') > 0",
		`ALTER TABLE public.docs ADD COLUMN cached text
          GENERATED ALWAYS AS (metaphone(body,8)) STORED`,
		"CREATE INDEX cached_lookup ON public.docs(cached)",
		"CREATE MATERIALIZED VIEW codes AS SELECT id,soundex(body) AS value FROM public.docs",
		"CREATE MATERIALIZED VIEW custom_codes AS SELECT custom.soundex(body) FROM public.docs",
		"CREATE MATERIALIZED VIEW constant_code AS SELECT soundex('Anne')")
	return d
}

func TestPG19LibcPhoneticText(t *testing.T) {
	d := libcSoundex(t)
	c, b := truthTextBrief(t, d)
	checkLibcCodes(t, b.CollationReindex)
	want := []string{"public.computed/btree", "public.restricted/btree"}
	if c.Status != Warn || !c.Incomplete || c.Total != 5 || c.SQLState != "" ||
		!slices.Equal(indexRows(c), want) || c.Totals["stored"] != 1 ||
		c.Totals["review"] != 2 || !strings.Contains(c.Reason, "phonetic") ||
		strings.Contains(c.Reason, "PostgreSQL 18") {
		t.Errorf("expected a narrow phonetic warning on PG%d: %+v", d.major, c)
	}
	step := stepIndex(t, b, "reindex_plan")
	if step.Owner != "operator" || !strings.Contains(step.Detail, "public.docs.cached") ||
		!strings.Contains(step.Detail, "public.restricted") ||
		!strings.Contains(step.Detail, "public.codes") {
		t.Errorf("missing manual comparisons: %+v", step)
	}
	verifySavedTextHandoff(t, d, b, "public.computed", "public.restricted",
		"public.docs.cached", "public.codes", "public.constant_code")
}

func checkLibcCodes(t *testing.T, re ReindexSection) {
	t.Helper()
	if re.Total != 2 || len(re.Items) != 2 || re.StoredTotal != 1 || len(re.Stored) != 1 ||
		re.Stored[0].Column != "public.docs.cached" || re.ReviewTotal != 2 ||
		len(re.Review) != 2 || re.Review[0].Name != "public.codes" ||
		re.Review[1].Name != "public.constant_code" || !re.InventoryComplete ||
		!re.needsOperator() || !strings.Contains(re.Reason, "phonetic") ||
		strings.Contains(re.Reason, "PostgreSQL 18") {
		t.Fatalf("lost or overstated risks: %+v", re)
	}
	for i, name := range []string{"public.computed", "public.restricted"} {
		if step := re.Items[i]; step.Index != name || step.Action != verifyTextIndex {
			t.Errorf("wanted only manual comparison for %s: %+v", name, step)
		}
	}
}

func TestPG19LibcPhoneticDestination(t *testing.T) {
	d := libcSoundex(t)
	tx, in := proofInput(t, d)
	// Earlier servers provide only the catalog control for this path.
	in.src.major = 19
	move := VersionChange{Old: 170012, New: 190000}
	re, err := destinationText(d.ctx, tx, in.src, move)
	if err != nil || re == nil {
		t.Fatalf("missing current phonetic dependencies: %+v, %v", re, err)
	}
	checkLibcCodes(t, *re)
	move.Old = 190000
	if re, err = destinationText(d.ctx, tx, in.src, move); re != nil || err != nil {
		t.Errorf("no movement: %+v, %v", re, err)
	}
}

func TestPG19LibcPhoneticScope(t *testing.T) {
	d := libcSoundex(t)
	tx, in := proofInput(t, d)
	for _, target := range []Target{
		{Major: 19, Method: BlueGreen}, {Major: 19, Method: Logical}, {Major: 18},
	} {
		in.target = target
		got, err := checkCollations(d.ctx, tx, in)
		if err != nil || got.Status != Pass || got.Total != 0 || len(got.Skipped) < 3 {
			t.Errorf("unaffected path %+v: %+v, %v", target, got, err)
		}
	}
}

func TestPG19LibcPhoneticGap(t *testing.T) {
	d := libcSoundex(t)
	tx, in := proofInput(t, d)
	broken := missingCatalog{tx, "pg_catalog.pg_rewrite"}
	c, err := checkCollations(d.ctx, broken, in)
	if err != nil || c.Status != Warn || !c.Incomplete || c.SQLState != "42P01" ||
		!c.inventoryGap || c.Totals["index"] != 2 || c.Totals["stored"] != 1 ||
		c.Total != 3 || !strings.Contains(c.Reason, "review") {
		t.Errorf("failed review must preserve confirmed risks and its gap: %+v %v", c, err)
	}
}

func TestPG19LibcPhoneticEmpty(t *testing.T) {
	d := newDB(t, "")
	d.exec(t, "CREATE FUNCTION soundex(text) RETURNS text LANGUAGE sql IMMUTABLE AS 'SELECT $1'",
		"CREATE TABLE public.local_data(word text)",
		"CREATE INDEX unrelated ON public.local_data(soundex(word))")
	tx, in := proofInput(t, d)
	got, err := checkCollations(d.ctx, tx, in)
	if err != nil || got.Status != Pass || got.Total != 0 || got.Incomplete ||
		!strings.Contains(got.Reason, "indirect") {
		t.Errorf("no fuzzystrmatch dependency here: %+v %v", got, err)
	}
}

// A physical move from PG14 still has a PG19 destination catalog. Exercise
// the same historical boundary against each server's actual available fields.
func TestPG19LibcPhoneticCatalogVersion(t *testing.T) {
	d := newDB(t, "")
	tx, in := proofInput(t, d)
	in.src.major = 19
	for _, old := range []int{140025, 170012, 180007} {
		move := VersionChange{Old: old, New: 190000}
		re, err := destinationText(d.ctx, tx, in.src, move)
		if err != nil || re == nil || !re.InventoryComplete || re.SQLState != "" {
			t.Fatalf("incomplete catalog on %d from %d: %+v %v", d.major, old, re, err)
		}
		missing := slices.ContainsFunc(re.Skipped, func(reason string) bool {
			return strings.HasPrefix(reason, "database: ")
		})
		if missing != (d.major < 15) {
			t.Errorf("catalog on %d from %d, skipped %v", d.major, old, re.Skipped)
		}
	}
}
