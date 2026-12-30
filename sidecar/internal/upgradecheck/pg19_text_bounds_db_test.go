package upgradecheck

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

func boundsTextSource(t *testing.T) liveDB {
	t.Helper()
	d := newDB(t, "")
	if d.major >= 15 {
		d = newDB(t, "LOCALE_PROVIDER icu ICU_LOCALE 'und' LC_COLLATE 'C' LC_CTYPE 'C'")
	}
	d.exec(t, "CREATE TABLE public.docs(id int PRIMARY KEY, body text)")
	return d
}

func TestPG19BoundsSearchIndexHandoff(t *testing.T) {
	d := boundsTextSource(t)
	d.exec(t, "CREATE INDEX docs_fts ON public.docs USING gin(to_tsvector('simple',body))")
	c, b := truthTextBrief(t, d)
	if d.major < 15 {
		// PG14 does not have non-libc database providers.
		if c.Status != Pass || len(b.CollationReindex.Items) != 0 {
			t.Fatalf("unexpected PG14 provider change: %+v", c)
		}
		return
	}
	if c.Status != Warn || c.Total != 1 || len(b.CollationReindex.Items) != 1 ||
		b.CollationReindex.Items[0].Index != "public.docs_fts" ||
		len(b.CollationReindex.Items[0].Collations) != 0 {
		t.Fatalf("expected one expression risk and no library drift: %+v", b.CollationReindex)
	}
	step := stepIndex(t, b, "reindex_plan")
	if step.Owner != "operator" || stepIndex(t, b, "post_upgrade").Owner != "operator" ||
		!strings.Contains(step.Detail, "public.docs_fts") ||
		!strings.Contains(strings.ToLower(step.Detail), "heap") {
		t.Errorf("checklist must leave search verification with the operator: %+v", b.Checklist)
	}
	verifySavedTextHandoff(t, d, b, "public.docs_fts")
}

type textReviewWire struct {
	Review []struct {
		Name, Kind, Reason string
	}
	Count int `json:"review_total"`
}

func parseTextReviews(t *testing.T, b Brief) textReviewWire {
	t.Helper()
	wire, err := json.Marshal(b.CollationReindex)
	if err != nil {
		t.Fatal(err)
	}
	var out textReviewWire
	if err := json.Unmarshal(wire, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPG19BoundsUnknownSearchExpressions(t *testing.T) {
	d := boundsTextSource(t)
	d.exec(t, "CREATE EXTENSION fuzzystrmatch",
		`CREATE INDEX predicate_text ON public.docs(id)
          WHERE to_tsvector('simple',body) @@ 'café'::tsquery`,
		`CREATE INDEX expression_bool ON public.docs
          ((to_tsvector('simple',body) @@ 'coffee'::tsquery))`,
		`CREATE INDEX numeric_only ON public.docs(id) WHERE id>12`,
		`CREATE MATERIALIZED VIEW public.phonetic AS SELECT id,soundex(body) AS code
          FROM public.docs`,
		`CREATE MATERIALIZED VIEW public.arithmetic AS SELECT id+1 AS n FROM public.docs`)
	c, b := truthTextBrief(t, d)
	re := parseTextReviews(t, b)
	if d.major < 15 {
		// A materialized soundex result can go stale even without a provider change.
		if c.Status != Warn || !c.Incomplete || c.Total != 1 || re.Count != 1 ||
			len(re.Review) != 1 || re.Review[0].Name != "public.phonetic" ||
			re.Review[0].Kind != "materialized view" {
			t.Fatalf("expected only the soundex review on libc: %+v %+v", c, re)
		}
		return
	}
	if c.Status == Pass || !c.Incomplete || re.Count != 3 || len(re.Review) != 3 ||
		c.Totals["review"] != 3 || b.Blockers.State != SectionUnknown ||
		len(b.CollationReindex.Items) != 0 {
		t.Errorf("unclassified objects are neither proven clean nor rebuild orders: %+v %+v", c, re)
	}
	want := map[string]string{"public.predicate_text": "partial index",
		"public.expression_bool": "expression index", "public.phonetic": "materialized view"}
	step := stepIndex(t, b, "reindex_plan")
	for _, item := range re.Review {
		if expected, ok := want[item.Name]; !ok || item.Kind != expected || item.Reason == "" ||
			step.Owner != "operator" || !strings.Contains(step.Detail, item.Name) {
			t.Errorf("invalid manual review %+v, step=%+v", item, step)
		}
		delete(want, item.Name)
	}
	if len(want) > 0 {
		t.Errorf("lost manual verification cases: %v", want)
	}
	verifySavedTextHandoff(t, d, b, "public.predicate_text", "public.expression_bool",
		"public.phonetic")
}

func TestPG19BoundsReviewSampling(t *testing.T) {
	d := boundsTextSource(t)
	for i := 0; i <= MaxRows; i++ {
		name := pgx.Identifier{fmt.Sprintf("query_%02d", i)}.Sanitize()
		d.exec(t, "CREATE INDEX "+name+` ON public.docs(id)
         WHERE to_tsvector('simple',body) @@ 'coffee'::tsquery`)
	}
	c, b := truthTextBrief(t, d)
	re := parseTextReviews(t, b)
	if d.major < 15 {
		if c.Status != Pass || len(re.Review) != 0 {
			t.Fatalf("unexpected review on libc: %+v", re)
		}
		return
	}
	if c.Status == Pass || !c.Incomplete || c.Total != MaxRows+1 || len(c.Rows) != MaxRows ||
		re.Count != MaxRows+1 || len(re.Review) != MaxRows ||
		!strings.Contains(stepIndex(t, b, "reindex_plan").Detail, fmt.Sprint(MaxRows+1)) {
		t.Errorf("review cap: status=%s raw=%d/%d brief=%d/%d", c.Status, len(c.Rows), c.Total,
			len(re.Review), re.Count)
	}
}

func TestPG19BoundsStoredSearchHandoff(t *testing.T) {
	d := boundsTextSource(t)
	d.exec(t, `ALTER TABLE public.docs ADD COLUMN keywords tsvector
        GENERATED ALWAYS AS (to_tsvector('simple',body)) STORED`)
	c, b := truthTextBrief(t, d)
	if d.major < 15 {
		if c.Status != Pass || b.CollationReindex.StoredTotal != 0 {
			t.Fatalf("libc control: %+v", b.CollationReindex)
		}
		return
	}
	if b.CollationReindex.StoredTotal != 1 || len(b.CollationReindex.Items) != 0 {
		t.Fatalf("stored work must be separate from index maintenance: %+v", b.CollationReindex)
	}
	verifySavedTextHandoff(t, d, b, "public.docs.keywords")
}

// The cutover signal is supplied. Catalogs, the saved brief, the producer,
// replay, findings and plan storage are real. No physical upgrade or repair.
func verifySavedTextHandoff(t *testing.T, d liveDB, b Brief, names ...string) {
	t.Helper()
	if err := schema.Bootstrap(d.ctx, d.pool); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	b.Database = d.name
	b.Hash = briefHash(b)
	saved, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil || !saved.Stored || saved.ID <= 0 {
		t.Fatalf("could not save upgrade evidence: %+v %v", saved, err)
	}
	id := fmt.Sprintf("version:major:%d->190000@2026-11-02T03:04:00Z", b.Source.VersionNum)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(id)}}
	p := newProducer(t, d, ev, nil, nil)
	for i := range 2 {
		res, err := p.Tick(d.ctx)
		if err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
		for _, name := range names {
			if i == 0 && !strings.Contains(strings.Join(res.Operator, " "), name) {
				t.Errorf("lost operator task for %s on first tick: %+v", name, res)
			}
			n := countRows(t, d, `SELECT count(*) FROM sage.findings f
              WHERE f.category='post_upgrade_review' AND f.status='open'
              AND f.occurrence_count=1 AND f.detail->>'change'=$1
              AND f.detail->>'operator_only'='true' AND recommended_sql=''
              AND strpos((f.detail->'work')::text, $2)>0
              AND NOT EXISTS (SELECT 1 FROM sage.plan_step s WHERE s.finding_id=f.id)`, id, name)
			if n != 1 {
				t.Errorf("tick %d: expected one durable review naming %s, got %d", i, name, n)
			}
		}
	}
	if countRows(t, d, `SELECT count(*) FROM sage.plan_step
      WHERE proposed_sql LIKE 'REINDEX%'
         OR proposed_sql LIKE 'REFRESH MATERIALIZED VIEW%'`) != 0 {
		t.Error("queued an unverified text operation")
	}
}
