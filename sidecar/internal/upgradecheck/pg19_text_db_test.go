package upgradecheck

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Exercise actual 17 to 19 and 18 to 19 applications of U5. The newest
// server is a catalog control only. PostgreSQL 14 has only the libc branch.
func TestPG19TruthTextBoundaries(t *testing.T) {
	d := ftsFixture(t, "")
	tx, in := proofInput(t, d)
	got, err := checkCollations(d.ctx, tx, in)
	if err != nil || len(indexRows(got)) != 0 || got.Status != Pass {
		t.Fatalf("libc should avoid a provider-change warning: %+v err=%v", got, err)
	}
	if d.major < 15 {
		return
	}
	providers := []string{"LOCALE_PROVIDER icu ICU_LOCALE 'und' LC_COLLATE 'C' LC_CTYPE 'C'"}
	if d.major >= 17 {
		providers = append(providers, "LOCALE_PROVIDER builtin BUILTIN_LOCALE 'C'")
	}
	for _, opts := range providers {
		t.Run(strings.Fields(opts)[1], func(t *testing.T) {
			src := ftsFixture(t, opts)
			seedTextRisks(t, src)
			checkTextPlan(t, src)
		})
	}
}

func seedTextRisks(t *testing.T, d liveDB) {
	t.Helper()
	d.exec(t, "CREATE EXTENSION fuzzystrmatch",
		`ALTER TABLE public.docs ADD COLUMN derived tsvector GENERATED ALWAYS AS
           (to_tsvector('simple'::regconfig,body)) STORED`,
		"CREATE INDEX docs_derived ON public.docs USING gin(derived)",
		"CREATE INDEX docs_meta ON public.docs (dmetaphone(body))",
		"CREATE INDEX docs_sound ON public.docs (soundex(body))",
		"CREATE SCHEMA unrelated",
		`CREATE FUNCTION unrelated.dmetaphone(text) RETURNS text
              LANGUAGE sql IMMUTABLE AS 'SELECT $1'`,
		"CREATE INDEX unrelated_meta ON public.docs (unrelated.dmetaphone(body))",
		"CREATE INDEX docs_body ON public.docs (body)")
}

func truthTextBrief(t *testing.T, d liveDB) (Check, Brief) {
	t.Helper()
	if d.major < 19 {
		target := Target{Major: 19, Provider: "self-managed"}
		rep, err := Run(d.ctx, d.pool, target, Options{})
		if err != nil {
			t.Fatalf("readiness: %v", err)
		}
		b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{})
		if err != nil {
			t.Fatalf("brief: %v", err)
		}
		return mustCheck(t, rep, "U5"), b
	}
	tx, in := proofInput(t, d)
	c, err := runOne(d.ctx, tx, check{"U5", "Text", checkCollations}, in)
	if err != nil {
		t.Fatalf("catalog control: %v", err)
	}
	return c, newBrief(truthReport(c, PGUpgrade), readBriefFacts(d.ctx, tx, in), BriefOptions{})
}

func checkTextPlan(t *testing.T, d liveDB) {
	t.Helper()
	u5, b := truthTextBrief(t, d)
	re := b.CollationReindex
	doc, err := json.Marshal(re)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ToLower(string(doc))
	indexed := strings.Join(indexRows(u5), ",")
	for _, name := range []string{"docs_fts_gin", "docs_fts_gist", "docs_trgm_gist",
		"docs_meta", "docs_sound", "docs_btree"} {
		if !strings.Contains(indexed, name+"/") || !strings.Contains(text, name) {
			t.Errorf("PG%d loses expression index %s in catalog/brief: %s", d.major, name, indexed)
		}
	}
	if u5.Status != Warn || strings.Contains(indexed, "unrelated_meta") ||
		strings.Contains(indexed, "docs_body/") || strings.Contains(indexed, "docs_derived/") {
		t.Errorf("misclassified PG19 text risks: %+v", u5)
	}
	if !strings.Contains(text, "postgresql 19") || !strings.Contains(text, "classification") ||
		!strings.Contains(text, "public.docs.derived") || !strings.Contains(text, "recomput") ||
		!strings.Contains(text, "expression") || !strings.Contains(text, "public.docs.v") {
		t.Errorf("PG%d index and stored-value work must be distinct: %s", d.major, text)
	}
	step := strings.ToLower(stepIndex(t, b, "reindex_plan").Detail)
	if !strings.Contains(step, "recomput") || !strings.Contains(step, "expression") {
		t.Errorf("index-only checklist cannot verify stored values: %s", step)
	}
	if strings.Contains(text, "postgresql 18") != (d.major < 18) ||
		strings.Contains(strings.ToLower(u5.Reason), "postgresql 18") != (d.major < 18) {
		t.Errorf("PG%d to PG19 crossed the wrong boundary: %s / %s", d.major, u5.Reason, text)
	}
}

func TestPG19TruthTextOverflow(t *testing.T) {
	probe := newDB(t, "")
	if probe.major < 15 {
		// The source has no non-libc database provider. Exercise a capped
		// drift inventory using this major's real ICU collation instead.
		probe.exec(t, `CREATE COLLATION public.old_sort
            (provider=icu,locale='en',version='0.0')`,
			"CREATE TABLE public.terms(id int PRIMARY KEY,w text COLLATE public.old_sort)")
		fillTextIndexes(t, probe, "(w)")
		return
	}
	d := newDB(t, "LOCALE_PROVIDER icu ICU_LOCALE 'und' LC_COLLATE 'C' LC_CTYPE 'C'")
	d.exec(t, "CREATE TABLE public.terms(id int PRIMARY KEY,w text)")
	fillTextIndexes(t, d, "USING gin(to_tsvector('simple',w))")
}

func fillTextIndexes(t *testing.T, d liveDB, expr string) {
	t.Helper()
	for i := 0; i <= MaxRows; i++ {
		name := pgx.Identifier{fmt.Sprintf("term_%02d", i)}.Sanitize()
		d.exec(t, "CREATE INDEX "+name+" ON public.terms "+expr)
	}
	u5, b := truthTextBrief(t, d)
	re := b.CollationReindex
	if re.Total != MaxRows+1 || len(re.Items) != MaxRows || u5.Status != Warn ||
		!strings.Contains(stepIndex(t, b, "reindex_plan").Detail, fmt.Sprint(MaxRows+1)) {
		t.Fatalf("PG%d count: U5=%d plan=%d sample=%d", d.major, u5.Total, re.Total, len(re.Items))
	}
}
