package executor

import (
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Text validation and leases must agree about the object. Admission still
// requires the approved upgrade, actual parent and server version.
func TestAnalyzeOnlyOneQualifiedParent(t *testing.T) {
	for _, name := range []string{"public.events", `"My Schema"."Quarter, ""A"""`, `public."t.x"`} {
		sql := "ANALYZE ONLY " + name
		if err := ValidateExecutorSQL(sql); err != nil {
			t.Fatalf("parent %s: %v", name, err)
		}
		targets := operatorLeaseTargets(sql)
		if len(targets) != 1 || targets[0] != name || analyzeRelation(sql) != name {
			t.Fatalf("wrong lease for %q: %v", name, targets)
		}
	}
	for _, sql := range []string{"ANALYZE ONLY", "ANALYZE ONLY t", "ANALYZE ONLY public.t (i)",
		"ANALYZE ONLY public.t, public.x", "ANALYZE ONLY public.t*", "ANALYZE ONLY public.t; SELECT 1",
		"ANALYZE ONLY pg_catalog.pg_class", `ANALYZE ONLY "sage"."audit.log"`,
		"ANALYZE ONLY public.t /*other*/", "ANALYZE ONLY x.y.z"} {
		if err := ValidateExecutorSQL(sql); !errors.Is(err, ErrDisallowedSQL) {
			t.Errorf("accepted %s: %v", sql, err)
		}
	}
}

// Use a dedicated database to verify the server-visible statement. No
// background writers can change the child's statistics while reading it.
func TestAnalyzeOnlyPartitionScopeByServerVersion(t *testing.T) {
	ctx := t.Context()
	db := testdb.PinnedPool(t, testdb.CreateDatabase(t, "analyze_only"))
	_, err := db.Exec(ctx, `CREATE TABLE public.events (id int) PARTITION BY LIST(id);
 CREATE TABLE public.leaf PARTITION OF public.events FOR VALUES IN (1)
 WITH (autovacuum_enabled=false);
 INSERT INTO public.events VALUES (1),(1)`)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := readAnalyzeTable(ctx, db, "public.events", 0)
	if err != nil || !parent.Parent || parent.Version < 140000 {
		t.Fatal(parent, err)
	}
	sql := "ANALYZE public.events"
	if parent.Version >= 180000 {
		sql = "ANALYZE ONLY public.events"
	}
	if err = ValidateExecutorSQL(sql); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
	var childUntouched, parentSampled bool
	err = db.QueryRow(ctx, `SELECT
 (SELECT reltuples<0 FROM pg_class WHERE oid='public.leaf'::regclass),
 EXISTS(SELECT FROM pg_statistic WHERE starelid='public.events'::regclass AND stainherit)`).
		Scan(&childUntouched, &parentSampled)
	if err != nil || !parentSampled || childUntouched != strings.Contains(sql, " ONLY ") {
		t.Fatalf("%s: parent=%v untouched child=%v err=%v", sql, parentSampled, childUntouched, err)
	}
}
