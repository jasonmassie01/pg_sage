package upgradecheck

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// Use real source reads and the live destination catalog on one server. The move
// is supplied, including a different patch on the same major. No physical upgrade.
// TestPostUpgradeDB_TwoChangeEventsAndEightProducersMakeOnePlan covers concurrency.
func keyDatabase(t *testing.T) liveDB {
	t.Helper()
	d := boundsTextSource(t)
	d.exec(t, "CREATE EXTENSION fuzzystrmatch",
		`CREATE COLLATION public.drift (provider=icu, locale='en', version='0.0')`,
		`CREATE TABLE public.people(id int PRIMARY KEY, name text COLLATE public.drift,
			alias varchar(64) COLLATE public.drift, other text COLLATE public.drift,
			phon text COLLATE public.drift GENERATED ALWAYS AS (soundex(name)) STORED)`,
		"INSERT INTO public.people(id, name) VALUES (1, 'test')",
		"CREATE INDEX ordinary ON public.people(name)",
		"CREATE INDEX nickname ON public.people(alias)",
		"CREATE INDEX generated_key ON public.people(phon)")
	return d
}

func cutoverBrief(t *testing.T, d liveDB) Brief {
	t.Helper()
	tx, err := catalogread.BeginSnapshot(d.ctx, d.pool, Tag, DefaultStatementTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(d.ctx) }()
	src, err := readSource(d.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	in := input{src: src}
	in.src.major = d.major - 1
	in.target = Target{Major: d.major, Method: PGUpgrade, Provider: "self-managed"}
	c, err := runOne(d.ctx, tx, checks()[4], in)
	if err != nil || c.SQLState != "" || c.Status != Warn {
		t.Fatalf("PG%d catalog evidence: %+v %v", d.major, c, err)
	}
	r := truthReport(c, PGUpgrade)
	r.SourceMajor, r.SourceVersionNum = in.src.major, in.src.major*10000
	r.Target = in.target
	return newBrief(r, readBriefFacts(d.ctx, tx, in), BriefOptions{})
}

func keyEvent(major int) string {
	return fmt.Sprintf("version:major:%d->%d@2026-11-02T03:04:00Z",
		(major-1)*10000, major*10000+99)
}

func keyTick(t *testing.T, d liveDB, major int) PostUpgradeResult {
	t.Helper()
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(keyEvent(major))}}
	p := newProducer(t, d, ev, nil, nil)
	p.opts.MaxTableBytes = 1 // leave all 50 steps available for index proposals
	out, err := p.Tick(d.ctx)
	if err != nil {
		t.Fatalf("handoff for PG%d on PG%d: %v", major, d.major, err)
	}
	return out
}

func storeKeyBrief(t *testing.T, d liveDB, b Brief) {
	t.Helper()
	if err := schema.Bootstrap(d.ctx, d.pool); err != nil {
		t.Fatal(err)
	}
	saveKeyInventory(t, d, b)
}

func requireReviews(t *testing.T, d liveDB, major int, names ...string) {
	t.Helper()
	for _, name := range names {
		n := countRows(t, d, `SELECT count(*) FROM sage.findings f
          WHERE category='post_upgrade_review' AND status='open' AND occurrence_count=1
          AND detail->>'change'=$1 AND strpos(detail->>'work',$2)>0
          AND recommended_sql='' AND detail->>'operator_only'='true'
          AND NOT EXISTS (SELECT FROM sage.plan_step s WHERE s.finding_id=f.id)`,
			keyEvent(major), name)
		if n != 1 {
			t.Errorf("missing durable operator-only review for %q, got %d", name, n)
		}
	}
}

func TestPG19EightCompleteKeys(t *testing.T) {
	d := keyDatabase(t)
	d.exec(t, "CREATE INDEX replace_partial ON public.people(name)",
		"CREATE INDEX replace_column ON public.people(name)",
		"CREATE INDEX replace_generated ON public.people(name)",
		"CREATE INDEX replace_plain ON public.people(phon)",
		"CREATE INDEX expr ON public.people(lower(name))")
	b := cutoverBrief(t, d)
	re := b.CollationReindex
	if !re.InventoryComplete || len(re.Items) != 8 {
		t.Fatalf("expected a complete sample of 8 indexes: %+v", re)
	}
	for _, x := range re.Items {
		manual := slices.Contains([]string{"public.generated_key", "public.replace_plain",
			"public.expr"}, x.Index)
		if re.manualIndex(x) != manual || (!manual && x.PlainTextKey == "") {
			t.Errorf("wrong source proof for %s, manual=%t, key=%q", x.Index, manual, x.PlainTextKey)
		}
	}
	storeKeyBrief(t, d, b)
	d.exec(t, "DROP INDEX replace_partial, replace_column, replace_generated, replace_plain",
		"CREATE INDEX replace_partial ON public.people(name) WHERE id > 1",
		"CREATE INDEX replace_column ON public.people(other)",
		"CREATE INDEX replace_generated ON public.people(phon)",
		"CREATE INDEX replace_plain ON public.people(name)",
		"CREATE INDEX new_drift ON public.people(name)")
	first, again := keyTick(t, d, d.major), keyTick(t, d, d.major)
	if len(first.Planned) != 1 || !slices.Equal(first.Planned, again.Existing) {
		t.Fatalf("restart changed the approved scope: %+v %+v", first, again)
	}
	assertKeyScope(t, d, "ordinary", "nickname")
	requireReviews(t, d, d.major, "public.generated_key", "public.expr", "public.replace_plain",
		"public.replace_partial", "public.replace_column", "public.replace_generated",
		"public.new_drift")
}

func assertKeyScope(t *testing.T, d liveDB, keys ...string) {
	t.Helper()
	if n := countRows(t, d, "SELECT count(*) FROM sage.plan_step"); n != len(keys) {
		t.Errorf("expected %d proposed indexes, got %d steps", len(keys), n)
	}
	for _, key := range keys {
		sql := "REINDEX INDEX CONCURRENTLY public." + key
		if n := countRows(t, d, `SELECT count(*) FROM sage.plan_step s
			JOIN sage.findings f ON f.id=s.finding_id
			WHERE s.proposed_sql=$1 AND f.recommended_sql=$1 AND f.status='open'`, sql); n != 1 {
			t.Errorf("expected one proposal and finding for %q, got %d", sql, n)
		}
	}
}

// The stored arm, including soundex, must be checked independently of the
// unrelated review arm. PG14 provides the libc-only control.
func TestPG19EightStoredAndMixedCaps(t *testing.T) {
	d := keyDatabase(t)
	for i := 0; i <= MaxRows; i++ {
		name := pgx.Identifier{fmt.Sprintf("v%02d", i)}.Sanitize()
		d.exec(t, "ALTER TABLE public.docs ADD COLUMN "+name+" tsvector")
	}
	for _, mixed := range []bool{false, true} {
		if mixed {
			for i := 0; i <= MaxRows; i++ {
				name := pgx.Identifier{fmt.Sprintf("p%02d", i)}.Sanitize()
				d.exec(t, "CREATE INDEX "+name+" ON public.docs(id) WHERE body IS NOT NULL")
			}
		}
		c, b := truthTextBrief(t, d)
		re := b.CollationReindex
		if d.major >= 15 && (re.StoredTotal != MaxRows+2 || len(re.Stored) >= re.StoredTotal ||
			re.InventoryComplete || (re.ReviewTotal > MaxRows) != mixed ||
			slices.ContainsFunc(re.Stored, func(s StoredTextStep) bool {
				return s.Column == "public.people.phon"
			})) {
			t.Fatalf("did not hide phon in the intended sample: %+v", c.Totals)
		}
		if len(re.Items) != 3 {
			t.Fatalf("expected three collated keys: %+v", re)
		}
		for _, x := range re.Items {
			wantManual := x.Index == "public.generated_key"
			if re.manualIndex(x) != wantManual || (!wantManual && x.PlainTextKey == "") {
				t.Errorf("mixed=%t wrong decision for %s (proof %q)", mixed, x.Index, x.PlainTextKey)
			}
		}
	}
	b := cutoverBrief(t, d)
	storeKeyBrief(t, d, b)
	keyTick(t, d, d.major)
	assertKeyScope(t, d, "ordinary", "nickname")
	requireReviews(t, d, d.major, "public.generated_key")
}

func TestPG19EightDriftLimit(t *testing.T) {
	d := keyDatabase(t)
	d.exec(t, "DROP INDEX generated_key, ordinary, nickname")
	var names []string
	for i := 0; i <= MaxRows; i++ {
		name := fmt.Sprintf("k%02d", i)
		d.exec(t, "CREATE INDEX "+pgx.Identifier{name}.Sanitize()+" ON public.people(name)")
		if i < MaxRows {
			names = append(names, name)
		}
		if i+1 >= MaxRows {
			re := cutoverBrief(t, d).CollationReindex
			if re.Total != i+1 || len(re.Items) != MaxRows || re.AtLeast ||
				slices.ContainsFunc(re.Items, re.manualIndex) {
				t.Errorf("%d independent keys: sample=%d, total=%d", i+1, len(re.Items), re.Total)
			}
		}
	}
	storeKeyBrief(t, d, cutoverBrief(t, d))
	keyTick(t, d, d.major)
	assertKeyScope(t, d, names...)
	requireReviews(t, d, d.major, "50 of 51", "public.k50")
}

// Exercise the real catalog count with a smaller LIMIT so the fixture needs
// three indexes instead of creating ten thousand in each database.
type oneLiveIndex struct{ pgx.Tx }

func (q oneLiveIndex) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return q.Tx.Query(ctx, sql, 1)
}

func TestPG19EightLiveOnlyTail(t *testing.T) {
	d := keyDatabase(t)
	tx, _ := currentCatalog(t, d)
	keys, err := readChangedIndexes(d.ctx, oneLiveIndex{tx}, d.major)
	if err != nil || len(keys) != 1 {
		t.Fatalf("bounded catalog: %v, %v", keys, err)
	}
	for _, brief := range []*Brief{nil, {CollationReindex: ReindexSection{
		Section: Section{State: SectionKnown}, InventoryComplete: true}}} {
		in := postUpgradeInput{Brief: brief, Change: VersionChange{Old: 160000, New: 170000},
			Reindex: keys, Fallback: []int64{99}}
		draft := buildPostUpgrade(in)
		advice := strings.Join(draft.Operator, " ")
		if len(draft.Plan.Steps) != 0 || !strings.Contains(advice, keys[0].Index) ||
			!strings.Contains(advice, "1 of 3") {
			t.Errorf("truncated live-only drift vanished or produced SQL: %+v", draft)
		}
	}
}

func TestPG19EightStaleMajorAndLegacyKey(t *testing.T) {
	d := keyDatabase(t)
	d.exec(t, "CREATE INDEX partial ON public.people(name) WHERE id>1")
	stale := 17
	if d.major == stale {
		stale = 18
	}
	legacy := ReindexSection{Section: Section{State: SectionKnown}, Total: 3}
	for _, name := range []string{"ordinary", "generated_key", "partial"} {
		legacy.Items = append(legacy.Items, ReindexStep{Index: "public." + name,
			Table: "public.people", Action: ReindexAction, Collations: []string{"drift"}})
	}
	b := Brief{Method: PGUpgrade, CollationReindex: legacy,
		Source: BriefVersion{Major: stale - 1}, Target: BriefVersion{Major: stale}}
	storeKeyBrief(t, d, b)
	r := keyTick(t, d, stale)
	if len(r.Planned) > 0 || countRows(t, d, "SELECT count(*) FROM sage.plan_step") > 0 ||
		openPostUpgradeFindings(t, d) > 0 {
		t.Errorf("stale event created proposals on PG%d: %+v", d.major, r)
	}
	requireReviews(t, d, stale, fmt.Sprintf("PostgreSQL %d", stale),
		fmt.Sprintf("PostgreSQL %d", d.major))
	b.Source.Major, b.Target.Major = d.major-1, d.major
	saveKeyInventory(t, d, b)
	keyTick(t, d, d.major)
	assertKeyScope(t, d, "ordinary")
	requireReviews(t, d, d.major, "public.generated_key", "public.partial", "public.nickname")
}
