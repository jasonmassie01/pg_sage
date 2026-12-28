package upgradecheck

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

func TestPG19ScopeCollationNoIndex(t *testing.T) {
	d := newDB(t, "")
	d.exec(t, `CREATE COLLATION public.no_keys (provider=icu, locale='en', version='0.0')`)
	var actual string
	if err := d.pool.QueryRow(d.ctx, `SELECT pg_collation_actual_version(
      'public.no_keys'::regcollation)`).Scan(&actual); err != nil ||
		actual == "" || actual == "0.0" {
		t.Fatalf("unexpected ICU version %q: %v", actual, err)
	}
	c, b := truthTextBrief(t, d)
	if c.Status != Warn || c.Total != 1 || c.Totals["collation"] != 1 ||
		len(b.CollationReindex.Items) != 0 {
		t.Fatalf("need pure collation drift: %+v", c)
	}
	data, err := json.Marshal(b.CollationReindex)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"no_keys", "0.0", actual} {
		if !strings.Contains(string(data), want) ||
			!strings.Contains(stepIndex(t, b, "reindex_plan").Detail, want) {
			t.Errorf("lost collation version %s: %s", want, data)
		}
	}
	if stepIndex(t, b, "reindex_plan").Owner != "operator" {
		t.Error("unassigned collation without a rebuild")
	}
	verifySavedTextHandoff(t, d, b, "no_keys")
}

func TestPG19ScopeDisjointTextReview(t *testing.T) {
	d := boundsTextSource(t)
	if err := schema.Bootstrap(d.ctx, d.pool); err != nil {
		t.Fatal(err)
	}
	d.exec(t, `CREATE COLLATION public.changed (provider=icu, locale='en', version='0.0')`,
		"CREATE TABLE public.names (id int PRIMARY KEY,name text COLLATE public.changed)",
		"CREATE INDEX changed_key ON public.names(name)",
		`CREATE INDEX predicate_text ON public.docs(id)
        WHERE to_tsvector('simple',body) @@ 'coffee'::tsquery`)
	c, b := truthTextBrief(t, d)
	if d.major >= 15 && (c.Totals["review"] == 0 || !c.Incomplete) {
		t.Fatalf("no text comparison for partial predicate: %+v", c)
	}
	b.Database = d.name
	b.QueryTime = QueryTimeSection{Section: Section{State: SectionKnown}, Total: 1,
		Items: []TableShare{{Table: "public.names", Share: 1, QueryIDs: []int64{901}}}}
	b.Hash = briefHash(b)
	if s, err := StoreBrief(d.ctx, d.pool, b); err != nil || !s.Stored || s.ID == 0 {
		t.Fatalf("save brief: %+v err=%v", s, err)
	}
	id := fmt.Sprintf("version:major:%d->190000@2026-11-02T03:04:00Z", b.Source.VersionNum)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(id)}}
	res, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
	if err != nil || len(res.Planned) != 1 {
		t.Fatalf("lost unrelated drift proposal: %+v err=%v", res, err)
	}
	work := strings.Join(res.Operator, " ")
	if strings.Contains(work, "public.changed_key") ||
		(d.major >= 15 && !strings.Contains(work, "public.predicate_text")) {
		t.Errorf("incorrect operator scope: %s", work)
	}
	n := countRows(t, d, `SELECT count(*) FROM sage.plan_step
        WHERE proposed_sql='REINDEX INDEX CONCURRENTLY public.changed_key'`)
	if n != 1 || countRows(t, d, `SELECT count(*) FROM sage.plan_step
        WHERE proposed_sql LIKE '%predicate_text%'`) != 0 {
		t.Errorf("expected only the verified change, got %d matching proposals", n)
	}
}

// Event injection, real saved brief and review storage. Never run a proposal.
func TestPG19ScopeMissingBoundary(t *testing.T) {
	for _, pair := range [][2]int{{}, {16, 17}, {17, 19}} {
		d := currentMajorStore(t)
		if pair[0] > 0 {
			b := Brief{Database: d.name, Method: PGUpgrade, Source: BriefVersion{Major: pair[0]},
				Target: BriefVersion{Major: pair[1]}, CollationReindex: ReindexSection{
					Section: Section{State: SectionKnown}, StoredTotal: 1,
					Stored: []StoredTextStep{{Column: "public.obsolete.stale"}}}}
			b.Hash = briefHash(b)
			if saved, err := StoreBrief(d.ctx, d.pool, b); err != nil || !saved.Stored {
				t.Fatalf("save older assessment: %+v %v", saved, err)
			}
		}
		const id = "version:major:180007->190000@2026-11-02T03:04:00Z"
		ev := fakeEvents{events: []changefeed.Event{versionEventOf(id)}}
		p := newProducer(t, d, ev, nil, nil)
		for range 2 {
			res, err := p.Tick(d.ctx)
			if err != nil || len(res.Planned) != 0 {
				t.Fatalf("unexpected plan for %v: %+v %v", pair, res, err)
			}
			n := countRows(t, d, `SELECT count(*) FROM sage.findings
             WHERE category='post_upgrade_review' AND status='open' AND occurrence_count=1
             AND recommended_sql='' AND detail->>'change'=$1
             AND detail->>'work' ILIKE '%text%' AND detail->>'work' ILIKE '%inventory%'
             AND detail->>'work' LIKE '%18%' AND detail->>'work' LIKE '%19%'
             AND detail->>'work' NOT LIKE '%public.obsolete.stale%'`, id)
			if n != 1 {
				t.Errorf("missing exact text assessment for prior %v: %+v", pair, res.Operator)
			}
		}
	}
}
