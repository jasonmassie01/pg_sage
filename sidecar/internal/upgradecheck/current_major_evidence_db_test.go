package upgradecheck

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/extschema"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// A catalog scan is useful at the newest supported major even when the server
// has no upgrade target. No checks here start an upgrade or fabricate a version.
func TestCurrentMajorCatalogKeepsSourceAndTargetEvidenceSeparate(t *testing.T) {
	d, other := newDB(t, ""), newDB(t, "")
	d.exec(t, "CREATE EXTENSION pg_trgm",
		`CREATE COLLATION public.legacy_sort (provider=icu, locale='en', version='0.0')`,
		`CREATE TABLE public.docs (body text COLLATE public.legacy_sort)`,
		"CREATE INDEX docs_body ON public.docs (body)")
	tx, in := currentCatalog(t, d)
	f := readBriefFacts(d.ctx, tx, in)
	if f.installedErr != nil || len(f.installed) != 1 || f.installed[0].name != "pg_trgm" ||
		f.available != nil || !strings.Contains(f.availableWhy, "no target_database") {
		t.Fatalf("missing member must leave pg_trgm unverified: %+v", f)
	}
	if !errors.Is(f.sharesErr, extschema.ErrExtensionAbsent) ||
		queryTimeSection(f).State != SectionUnknown {
		t.Fatalf("unexpected query share without pg_stat_statements: %+v", f)
	}
	if f.reindexErr != nil || f.reindexTotal != 1 || len(f.reindex) != 1 ||
		f.reindex[0].Index != "public.docs_body" || f.reindex[0].Table != "public.docs" ||
		!slices.Equal(f.reindex[0].Collations, []string{"legacy_sort"}) {
		t.Fatalf("wrong collation evidence: %+v", f)
	}
	c, err := checkCollations(d.ctx, tx, in)
	if err != nil || c.Status != Warn || !slices.ContainsFunc(c.Rows, func(r Row) bool {
		return r["kind"] == "collation" && r["name"] == "legacy_sort" && r["recorded"] == "0.0"
	}) {
		t.Fatalf("source did not report its changed collation: %+v, error %v", c, err)
	}
	in.opts = Options{TargetDB: other.pool, TargetDatabase: other.name}
	available, reason := targetVersions(d.ctx, in, f.installed)
	if reason != "" || !slices.Contains(available["pg_trgm"], f.installed[0].version) {
		t.Fatalf("same-version inventory: %v, reason %q", available, reason)
	}
	in.target.Major--
	available, reason = targetVersions(d.ctx, in, f.installed)
	if available != nil || !strings.Contains(reason, other.name) ||
		!strings.Contains(reason, "not the target") {
		t.Fatalf("wrong member accepted: %v, reason %q", available, reason)
	}
}

func TestCurrentMajorQueryShareWithoutTarget(t *testing.T) {
	d := newDBOn(t, testdb.Exclusive(t, "preserve measured statement shares"), "")
	d.exec(t, "CREATE EXTENSION pg_stat_statements",
		"CREATE TABLE public.tickets AS SELECT g AS id FROM generate_series(1,5000) g",
		"SELECT sum(id) FROM public.tickets")
	tx, _ := currentCatalog(t, d)
	shares, n, err := readTableShares(d.ctx, tx)
	var preloaded bool
	const settings = `SELECT 'pg_stat_statements' = ANY(string_to_array(
	    replace(current_setting('shared_preload_libraries'), ' ', ''), ','))`
	if e := tx.QueryRow(d.ctx, settings).Scan(&preloaded); e != nil {
		t.Fatalf("read preload status: %v", e)
	}
	if !preloaded && sqlState(err) == "55000" {
		if got := queryTimeSection(briefFacts{sharesErr: err}); got.State != SectionUnknown ||
			got.SQLState != "55000" || len(got.Items) != 0 {
			t.Fatalf("unloaded extension presented as a measurement: %+v", got)
		}
		return
	}
	if err != nil || n != 1 || len(shares) != 1 || shares[0].Table != "public.tickets" ||
		shares[0].Share <= 0 || shares[0].Share > 1 || len(shares[0].QueryIDs) == 0 {
		t.Fatalf("unexpected share for tickets: %+v, total %d, error %v", shares, n, err)
	}
	var id int64
	const sql = `SELECT queryid FROM pg_stat_statements
        WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
        AND query='SELECT sum(id) FROM public.tickets'`
	if err := tx.QueryRow(d.ctx, sql).Scan(&id); err != nil ||
		id == 0 || !slices.Contains(shares[0].QueryIDs, id) {
		t.Fatalf("shares %+v lack the measured query %d, error %v", shares, id, err)
	}
}

func currentMajorStore(t *testing.T) liveDB {
	t.Helper()
	d := newDB(t, "")
	if err := schema.Bootstrap(d.ctx, d.pool); err != nil {
		t.Fatalf("bootstrap on PG%d: %v", d.major, err)
	}
	return d
}

// The upgrade event is supplied. The server, unresolved collation, evidence,
// step finding and proposed plan are real. Do not execute the proposed reindex.
func TestCurrentMajorRechecksTheBriefAfterCutover(t *testing.T) {
	d := currentMajorStore(t)
	d.exec(t, `CREATE COLLATION public.old_sort (provider=icu, locale='en', version='0.0')`,
		"CREATE TABLE public.notes (body text COLLATE public.old_sort)",
		"CREATE INDEX notes_body ON public.notes (body)",
		"CREATE INDEX notes_other ON public.notes (body)")
	live := countRows(t, d, "SELECT current_setting('server_version_num')::int")
	id := fmt.Sprintf("version:major:%d->%d@2026-11-02T03:04:00Z", (d.major-1)*10000, live)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(id), versionEventOf(id)}}
	producer := newProducer(t, d, ev, nil, nil)
	missing, err := producer.Tick(d.ctx)
	if err != nil || len(missing.Planned) != 0 || openPostUpgradeFindings(t, d) != 0 {
		t.Fatalf("missing evidence produced a proposal: %+v, error %v", missing, err)
	}
	savePriorBrief(t, d)
	d.exec(t, "DROP INDEX public.notes_other")
	res, err := producer.Tick(d.ctx)
	if err != nil || len(res.Planned) != 1 || len(res.Existing) != 0 {
		t.Fatalf("expected one proposed plan: %+v, error %v", res, err)
	}
	plan, err := changeplan.NewStore(d.pool).Get(d.ctx, res.Planned[0])
	if err != nil || plan.OriginRef != originRef(d.name, live) ||
		plan.Status != changeplan.StatusProposed || len(plan.Steps) == 0 {
		t.Fatalf("read proposed plan: %+v, error %v", plan, err)
	}
	checkCurrentSteps(t, d, res, plan)
	again, err := producer.Tick(d.ctx)
	if err != nil || !slices.Equal(again.Existing, res.Planned) || len(again.Planned) != 0 ||
		countRows(t, d, "SELECT count(*) FROM sage.plan") != 1 ||
		openPostUpgradeFindings(t, d) != len(plan.Steps) {
		t.Fatalf("duplicate event changed the proposal: %+v, error %v", again, err)
	}
}

func savePriorBrief(t *testing.T, d liveDB) {
	t.Helper()
	b := Brief{Database: d.name, Method: PGUpgrade, Source: BriefVersion{Major: d.major - 1},
		Target: BriefVersion{Major: d.major}, CollationReindex: ReindexSection{
			Section: Section{State: SectionKnown}, Total: 2, Items: []ReindexStep{
				{Action: ReindexAction, Table: "public.notes", Index: "public.notes_body"},
				{Action: ReindexAction, Table: "public.notes", Index: "public.notes_other"},
			}}}
	b.Hash = briefHash(b)
	got, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil || !got.Stored || got.ID <= 0 {
		t.Fatalf("failed to store the historical brief: %+v, error %v", got, err)
	}
	b.QueryTime = QueryTimeSection{Section: Section{State: SectionKnown}, Total: 1,
		Items: []TableShare{{Table: "public.notes", Share: 1, QueryIDs: []int64{908}}}}
	updated, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil || updated.Stored || got.ID != updated.ID || briefRows(t, d) != 1 {
		t.Fatalf("a share-only refresh changed the brief identity: %+v, error %v", updated, err)
	}
}

func checkCurrentSteps(t *testing.T, d liveDB, res PostUpgradeResult, plan changeplan.Plan) {
	t.Helper()
	if d.major >= 18 {
		if len(plan.Steps) != 1 || len(res.Skipped) != 1 ||
			!strings.Contains(res.Skipped[0], StatisticsCarriedOver) {
			t.Fatalf("expected only reindex and a skipped ANALYZE, steps=%v %+v", plan.Steps, res)
		}
	} else if len(plan.Steps) != 2 || plan.Steps[0].ProposedSQL != "ANALYZE public.notes" {
		t.Fatalf("expected ANALYZE before reindex on PG%d: %+v", d.major, plan.Steps)
	}
	last := plan.Steps[len(plan.Steps)-1]
	const sql = "REINDEX INDEX CONCURRENTLY public.notes_body"
	if last.ProposedSQL != sql || last.FindingID == nil ||
		!slices.Equal(last.TargetQueryIDs, []int64{908}) {
		t.Fatalf("wrong live index, finding or query targets: %+v", last)
	}
	if n := countRows(t, d, `SELECT count(*) FROM sage.findings WHERE id=$1 AND
        category=$2 AND status='open' AND recommended_sql=$3`,
		*last.FindingID, PostUpgradeCategory, sql); n != 1 {
		t.Fatalf("expected one matching finding for the proposed reindex, got %d", n)
	}
}
