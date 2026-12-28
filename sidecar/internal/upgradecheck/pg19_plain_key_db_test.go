package upgradecheck

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// An unrelated review tail must not suppress a proved ordinary index.
// The same index name can, however, denote a different definition after cutover.
func TestPG19ScopePlainKeyCutover(t *testing.T) {
	d := boundsTextSource(t)
	createKeyInventory(t, d)
	c, b := truthTextBrief(t, d)
	re := b.CollationReindex
	if d.major >= 15 && (c.Totals["review"] <= MaxRows || re.InventoryComplete) {
		t.Fatalf("expected truncated expression inventory: %+v", c.Totals)
	}
	seen := 0
	for _, item := range re.Items {
		if item.Index == "public.z_plain" {
			seen++
			if re.manualIndex(item) {
				t.Error("lost proof for an unrelated ordinary text key")
			}
		} else if d.major >= 15 && !re.manualIndex(item) {
			t.Errorf("lost required operator review for %s", item.Index)
		}
	}
	if seen != 1 || len(re.Items) != 4 {
		t.Fatalf("drift inventory %d plain, %d total", seen, len(re.Items))
	}
	if d.major < 15 {
		return // The libc source does not cross a text classification boundary.
	}
	saveKeyInventory(t, d, b)
	d.exec(t, "DROP INDEX public.z_plain",
		`CREATE INDEX z_plain ON public.people(name) WHERE name <> 'coffee'`)
	id := fmt.Sprintf("version:major:%d->190000@2026-11-02T03:04:00Z", b.Source.VersionNum)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(id)}}
	result, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
	if err != nil || !strings.Contains(strings.Join(result.Operator, " "), "public.z_plain") {
		t.Fatalf("lost the replacement at cutover: %+v %v", result, err)
	}
	if countRows(t, d, `SELECT count(*) FROM sage.plan_step
        WHERE proposed_sql LIKE 'REINDEX%'`) != 0 {
		t.Fatal("offered a rebuild based on an obsolete definition")
	}
}

func createKeyInventory(t *testing.T, d liveDB) {
	t.Helper()
	if err := schema.Bootstrap(d.ctx, d.pool); err != nil {
		t.Fatal(err)
	}
	d.exec(t, `CREATE COLLATION public.drift (provider=icu, locale='en', version='0.0')`,
		`CREATE TABLE public.people (id int PRIMARY KEY, name text COLLATE public.drift,
         norm text COLLATE public.drift GENERATED ALWAYS AS (lower(name)) STORED)`,
		"CREATE INDEX z_plain ON public.people(name)",
		"CREATE INDEX z_stored ON public.people(norm)",
		"CREATE INDEX z_expr ON public.people(lower(name))",
		"CREATE INDEX z_partial ON public.people(name) WHERE id>1")
	for i := 0; i <= MaxRows; i++ {
		ident := pgx.Identifier{fmt.Sprintf("aa_%02d", i)}.Sanitize()
		d.exec(t, "CREATE INDEX "+ident+` ON public.docs(id)
			WHERE to_tsvector('simple', body) @@ 'coffee'::tsquery`)
	}
}

func saveKeyInventory(t *testing.T, d liveDB, b Brief) {
	t.Helper()
	b.Database = d.name
	b.QueryTime = QueryTimeSection{Section: Section{State: SectionKnown}, Total: 1,
		Items: []TableShare{{Table: "public.people", Share: 1, QueryIDs: []int64{901}}}}
	b.Hash = briefHash(b)
	if s, err := StoreBrief(d.ctx, d.pool, b); err != nil || !s.Stored || s.ID == 0 {
		t.Fatalf("save brief: %+v err=%v", s, err)
	}
}
