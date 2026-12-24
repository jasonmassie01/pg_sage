package schemadebt

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The pg_hint_plan extension's serial key triggered an int4 migration review
// even on an empty database. Use plpgsql for the same membership transition
// on every server, including hosts without the optional extension.
func TestExtensionMembersStayOutOfReviewEvidence(t *testing.T) {
	ctx := t.Context()
	p, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "review_members"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	if err = schema.Bootstrap(ctx, p); err != nil {
		t.Fatal(err)
	}
	_, err = p.Exec(ctx, `CREATE SCHEMA shared;
 CREATE TABLE shared.plugin_state (id serial PRIMARY KEY);
 CREATE TABLE shared.orders (id serial PRIMARY KEY);
 ALTER EXTENSION plpgsql ADD TABLE shared.plugin_state`)
	if err != nil {
		t.Fatal(err)
	}
	checkReviewMembers(t, p, 1)
	// Identical name and shape. Membership alone governs visibility.
	if _, err = p.Exec(ctx, "ALTER EXTENSION plpgsql DROP TABLE shared.plugin_state"); err != nil {
		t.Fatal(err)
	}
	checkReviewMembers(t, p, 2)
}

func checkReviewMembers(t *testing.T, p *pgxpool.Pool, want int) {
	t.Helper()
	end := time.Now().UTC().Truncate(time.Hour)
	db := p.Config().ConnConfig.Database
	pack, err := workpack.Build(t.Context(), p, workpack.Request{
		Database: db, Platform: "postgres", PGVersion: "unknown", HourlyDays: 35,
		Window: workpack.Window{From: end.AddDate(0, 0, -14), To: end}, Now: end,
		Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	var s workpack.Schema
	var indexes workpack.Indexes
	if err = json.Unmarshal(pack.File("schema.json"), &s); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(pack.File("indexes.json"), &indexes); err != nil {
		t.Fatal(err)
	}
	if s.TablesTotal != want || len(s.Tables) != want || s.ColumnsTotal != want ||
		indexes.Total != want || len(indexes.Indexes) != want {
		t.Fatalf("want %d visible tables, columns and indexes, got %+v %+v", want, s, indexes)
	}
	src := NewDBSource(p, catalogread.New(p, catalogread.Default()))
	items, _, err := New(src, Options{}).Generate(t.Context(), pack,
		candidate.Env{Database: db, WindowDays: 14})
	_, keys, _ := Totals(items)
	if err != nil || keys != want {
		t.Fatalf("want %d application keys, got %d: %v", want, keys, err)
	}
	for i, name := range []string{"orders", "plugin_state"}[:want] {
		if s.Tables[i].Table != "shared."+name || indexes.Indexes[i].Schema != "shared" ||
			indexes.Indexes[i].Index != name+"_pkey" {
			t.Fatalf("missing application table or index: %s", name)
		}
		byTarget(t, items, KindInt4Key, "shared."+name+".id")
	}
}
