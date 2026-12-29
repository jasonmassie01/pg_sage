package analyzer

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/catalogfacts"
	"github.com/pg-sage/sidecar/internal/collector"
)

// A rule runs on one cycle goroutine. The persistence race is tested below.
func TestObservedIndexWindow(t *testing.T) {
	now := resetT
	for _, oid := range []uint32{1, math.MaxUint32} {
		s := resetSnap(0, oid, now.Add(-15*day))
		e := resetExtras(time.Time{}, &now)
		if got := ruleUnusedIndexes(s, nil, unusedCfg(), e); len(got) != 0 {
			t.Fatalf("oid %d proposed before a clean window: %+v", oid, got)
		}
		last := now
		now = now.Add(7 * day)
		for _, scans := range []int64{0, 42} {
			s.Indexes[0].IdxScan = scans
			if scans != 0 {
				s.Indexes[0].LastIdxScan = &last
			}
			got := ruleUnusedIndexes(s, nil, unusedCfg(), e)
			if len(got) != 1 || got[0].Detail["drop_index_oid"] != int64(oid) ||
				got[0].RecommendedSQL != DropIndexSQL("public", "idx_x") ||
				got[0].RollbackSQL != s.Indexes[0].IndexDef+";" {
				t.Errorf("oid %d scans %d lost its target or SQL: %+v", oid, scans, got)
			}
			if len(got) == 1 && (got[0].Detail["table_oid"] != nil ||
				got[0].Detail["database_oid"] != nil) {
				t.Errorf("legacy sample acquired invented parent identities: %+v", got)
			}
		}
	}
}

func TestObservedIndexRejectsUnknownLiveTarget(t *testing.T) {
	s := usageSnap(1, ago(8*day))
	s.Indexes[0].Facts = &catalogfacts.Index{AM: "btree", Keys: 1, Names: []string{"x"}}
	s.Indexes[0].IndexBytes = 11 << 20
	for _, oid := range []uint32{0, 275} {
		s.Indexes[0].IndexRelID = oid
		for _, f := range ruleUnusedIndexes(s, nil, unusedCfg(), defaultExtras()) {
			if f.RecommendedSQL != "" || f.RollbackSQL != "" || f.ActionRisk == "safe" {
				t.Errorf("incomplete catalog identity became executable: %+v", f)
			}
		}
	}
}

func TestObservedIndexAmbiguousName(t *testing.T) {
	s := usageSnap(1, ago(8*day))
	a, b := s.Indexes[0], s.Indexes[0]
	a.SchemaName, a.IndexRelName, a.IndexRelID = "app.eu", "x", 19
	b.SchemaName, b.IndexRelName, b.IndexRelID = "app", "eu.x", 20
	a.IndexDef = `CREATE INDEX x ON "app.eu".orders USING btree (x)`
	b.IndexDef = `CREATE INDEX "eu.x" ON app.orders USING btree (x)`
	s.Indexes = []collector.IndexStats{a, b}
	for _, f := range ruleUnusedIndexes(s, nil, unusedCfg(), defaultExtras()) {
		if f.ObjectIdentifier == "app.eu.x" && f.RecommendedSQL != "" {
			t.Errorf("two objects share the same actionable name: %+v", f)
		}
	}
	s.Indexes = s.Indexes[:1]
	got := ruleUnusedIndexes(s, nil, unusedCfg(), defaultExtras())
	if len(got) != 1 || got[0].RecommendedSQL != DropIndexSQL("app.eu", "x") {
		t.Fatalf("a single unambiguous quoted name stopped working: %+v", got)
	}
}

func TestObservedIndexCatalog(t *testing.T) {
	pool := partitionDB(t, "observed_catalog",
		`CREATE TABLE public.events (id int, x int, y int, z int, payload text)
		 PARTITION BY RANGE (id)`,
		"CREATE TABLE public.slice PARTITION OF public.events DEFAULT",
		`INSERT INTO public.events
		 SELECT g, g, g, g, repeat('a',448) FROM generate_series(1,24576) g`,
		"CREATE INDEX ix_parent ON public.events (id) INCLUDE (payload)",
		"CREATE INDEX ix_leaf ON public.slice (x) INCLUDE (payload)",
		"CREATE INDEX ix_copy1 ON public.slice (y)",
		"CREATE INDEX ix_copy2 ON public.slice (y)",
		"CREATE INDEX ix_tree1 ON public.events (z)",
		"CREATE INDEX ix_tree2 ON public.events (z)")
	assertUnusedIndexBytes(t, pool, "ix_parent", "ix_leaf")
	cfg := wraparoundDBConfig()
	cfg.Analyzer.UnusedIndexWindowDays = 7
	s := collectOneSnapshot(t, pool, cfg)
	now := dbNow(t, pool)
	e := resetExtras(time.Time{}, &now)
	if got := ruleUnusedIndexes(s, nil, cfg, e); len(got) != 0 {
		t.Fatalf("first sample: %+v", got)
	}
	now = now.Add(8 * day)
	got := ruleUnusedIndexes(s, nil, cfg, e)
	got = append(got, ruleDuplicateIndexes(s, nil, cfg, e)...)
	want := map[string]bool{
		"public.ix_parent": true, "public.ix_leaf": false,
		"public.ix_copy2": false, "public.ix_tree2": true,
	}
	for _, f := range got {
		parent, found := want[f.ObjectIdentifier]
		if !found {
			t.Errorf("unexpected drop target: %+v", f)
			continue
		}
		checkCatalogObservation(t, pool, f, parent)
		delete(want, f.ObjectIdentifier)
	}
	if len(want) != 0 {
		t.Fatalf("missing targets %v, got %v", want, identsOf(got))
	}
}

func checkCatalogObservation(t *testing.T, pool *pgxpool.Pool, f Finding, parent bool) {
	t.Helper()
	var db, table, index int64
	err := pool.QueryRow(t.Context(), `SELECT d.oid::bigint,i.indrelid::bigint,i.indexrelid::bigint
		FROM pg_catalog.pg_index i CROSS JOIN pg_catalog.pg_database d
		WHERE i.indexrelid=$1::text::regclass AND d.datname=current_database()`,
		f.ObjectIdentifier).Scan(&db, &table, &index)
	if err != nil || db <= 0 || table <= 0 || index <= 0 {
		t.Fatalf("catalog identity for %s: %d/%d/%d %v", f.ObjectIdentifier, db, table, index, err)
	}
	if f.Detail["drop_index_oid"] != index || f.Detail["table_oid"] != table ||
		f.Detail["database_oid"] != db {
		t.Errorf("want live identity %d/%d/%d, got %+v", db, table, index, f)
	}
	if parent {
		if f.RecommendedSQL != "" || f.RollbackSQL != "" || f.ActionRisk != "high_risk" ||
			f.Detail["manual_sql"] == nil || f.Detail[DetailApprovalRequired] == nil {
			t.Errorf("parent must stay advisory: %+v", f)
		}
	} else if f.RecommendedSQL == "" || f.RollbackSQL == "" {
		t.Errorf("lost ordinary SQL: %+v", f)
	}
}

func observedProposal(name string, oid int64) Finding {
	f := unusedIndexFinding(collector.IndexStats{
		SchemaName: "public", RelName: "orders", IndexRelName: name,
		IndexDef: "CREATE INDEX " + name + " ON public.orders (id)",
	}, "public."+name, nil, 8)
	f.Detail["database_oid"] = int64(201)
	f.Detail["table_oid"] = int64(301)
	f.Detail["drop_index_oid"] = oid
	f.Detail["stats_epoch"] = resetT.Add(-20 * day).Format(time.RFC3339)
	f.Detail["unused_since"] = resetT.Add(-8 * day).Format(time.RFC3339)
	return f
}

func saveObserved(t *testing.T, p *pgxpool.Pool, f Finding) (id int64, count int) {
	t.Helper()
	if err := UpsertFindings(t.Context(), p, []Finding{f}); err != nil {
		t.Fatalf("save observation: %v", err)
	}
	err := p.QueryRow(t.Context(), `SELECT id, occurrence_count FROM sage.findings
		WHERE category=$1 AND object_identifier=$2 AND status='open'`,
		f.Category, f.ObjectIdentifier).Scan(&id, &count)
	if err != nil || id <= 0 {
		t.Fatalf("open %s row %d: %v", f.ObjectIdentifier, id, err)
	}
	return id, count
}

func TestObservedIndexRefresh(t *testing.T) {
	pool, _, _ := clockDB(t, "observed_refresh")
	for key, next := range map[string]any{
		"drop_index_oid": int64(402), "table_oid": int64(302), "database_oid": int64(202),
		"stats_epoch":    resetT.Add(-9 * day).Format(time.RFC3339),
		"unused_since":   resetT.Add(-7 * day).Format(time.RFC3339),
		"keep_index_oid": int64(502), "keep_index": "public.other",
		"usage_evidence": "last_idx_scan", "index_def": "CREATE INDEX changed ON orders(id)",
	} {
		t.Run(key, func(t *testing.T) {
			f := observedProposal("ix_"+key, 401)
			if strings.HasPrefix(key, "keep_") {
				f.Category = "duplicate_index"
				f.Detail["keep_index_oid"] = int64(501)
				f.Detail["keep_index"] = "public.kept"
			}
			old, _ := saveObserved(t, pool, f)
			f.Detail["observed_days"] = 9
			if got, count := saveObserved(t, pool, f); got != old || count != 2 {
				t.Fatalf("same evidence changed ID %d to %d, count %d", old, got, count)
			}
			f.Detail[key] = next
			id, count := saveObserved(t, pool, f)
			if id == old || count != 1 {
				t.Fatalf("new %s inherited row %d or occurrence count %d", key, id, count)
			}
			var retired bool
			err := pool.QueryRow(t.Context(), `SELECT status='resolved' AND resolved_at IS NOT NULL
				AND occurrence_count=2 AND detail->($2::text) IS DISTINCT FROM
				(SELECT detail->($2::text) FROM sage.findings WHERE id=$3)
				FROM sage.findings WHERE id=$1`, old, key, id).Scan(&retired)
			if err != nil || !retired {
				t.Fatalf("old row changed its binding or vanished: retired=%v %v", retired, err)
			}
		})
	}
}

func TestObservedIndexLegacyRows(t *testing.T) {
	pool, _, _ := clockDB(t, "observed_legacy")
	for name, old := range map[string]string{
		"absent": "{}", "null": `{"drop_index_oid":null}`,
		"zero": `{"drop_index_oid":0}`, "text": `{"drop_index_oid":"401"}`,
		"array": `{"drop_index_oid":[401]}`, "big": `{"drop_index_oid":4294967297}`,
		"fraction": `{"drop_index_oid":401.1}`,
	} {
		f := observedProposal("ix_"+name, 401)
		var prior int64
		err := pool.QueryRow(t.Context(), `INSERT INTO sage.findings
			(category,severity,object_type,object_identifier,title,detail,status,recommended_sql)
			VALUES ('unused_index','warning','index',$1,'old',$2::jsonb,'open',$3) RETURNING id`,
			f.ObjectIdentifier, old, f.RecommendedSQL).Scan(&prior)
		if err != nil {
			t.Fatal(err)
		}
		id, count := saveObserved(t, pool, f)
		if id == prior || count != 1 {
			t.Errorf("legacy %s proposal %d inherited identity on row %d", name, prior, id)
		}
	}
}

func TestObservedIndexAfterAction(t *testing.T) {
	pool, _, _ := clockDB(t, "observed_after")
	f := observedProposal("ix_reopened", 401)
	id, action := insertActionResolved(t, pool, f, time.Minute)
	raw, err := findingDetailJSON(f)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(t.Context(), `UPDATE sage.findings SET detail=$2,recommended_sql=$3,
		rollback_sql=$4, object_type='index' WHERE id=$1`, id, raw, f.RecommendedSQL, f.RollbackSQL)
	if err != nil {
		t.Fatal(err)
	}
	at := dbNow(t, pool)
	for _, age := range []time.Duration{2 * time.Minute, 0} {
		res, err := UpsertFindingsObserved(t.Context(), pool, []Finding{f},
			Evidence{CollectedAt: at.Add(-age), Window: time.Hour})
		want := 0
		if age == 0 {
			want = 1
		}
		if err != nil || len(res.Opened) != want || len(res.Reopened) != 0 ||
			countFindingRows(t, pool, f.Category, f.ObjectIdentifier, "open") != want {
			t.Fatalf("age %s: want %d new rows, no reused ID, got %+v %v", age, want, res, err)
		}
	}
	var intact bool
	err = pool.QueryRow(t.Context(), `SELECT status='resolved' AND action_log_id=$2
		FROM sage.findings WHERE id=$1`, id, action).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("old action binding changed: %v %v", intact, err)
	}
}

func TestObservedIndexConcurrentRefresh(t *testing.T) {
	pool, _, _ := clockDB(t, "observed_race")
	f := observedProposal("ix_race", 401)
	old, _ := saveObserved(t, pool, f)
	next := observedProposal("ix_race", 402)
	ctx := context.Background()
	errs := make(chan error, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			errs <- UpsertFindings(ctx, pool, []Finding{next})
		}()
	}
	close(start)
	for range 2 {
		if err := <-errs; err != nil {
			t.Errorf("concurrent change: %v", err)
		}
	}
	id, count := openFindingID(t, pool, f.ObjectIdentifier)
	var intact bool
	err := pool.QueryRow(ctx, `SELECT status='resolved' AND detail->>'drop_index_oid'='401'
		FROM sage.findings WHERE id=$1`, old).Scan(&intact)
	if id == old || count != 2 || err != nil || !intact {
		t.Fatalf("old %d intact=%v new %d count %d: %v", old, intact, id, count, err)
	}
}

func TestObservedIndexRetireAndOpenAtomic(t *testing.T) {
	pool, _, _ := clockDB(t, "observed_atomic")
	original := observedProposal("ix_atomic", 401)
	old, _ := saveObserved(t, pool, original)
	_, err := pool.Exec(t.Context(), `CREATE FUNCTION public.reject_replacement() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'cannot record replacement'; END $$;
		CREATE TRIGGER reject_replacement BEFORE INSERT ON sage.findings
		FOR EACH ROW EXECUTE FUNCTION public.reject_replacement()`)
	if err != nil {
		t.Fatal(err)
	}
	next := observedProposal("ix_atomic", 402)
	res, err := UpsertFindingsWithResult(t.Context(), pool, []Finding{next})
	if err == nil || !strings.Contains(err.Error(), "cannot record replacement") ||
		len(res.Failed) != 1 || len(res.Opened) != 0 {
		t.Fatalf("failed replacement not reported: %+v %v", res, err)
	}
	id, count := openFindingID(t, pool, original.ObjectIdentifier)
	var oid string
	err = pool.QueryRow(t.Context(), `SELECT detail->>'drop_index_oid'
		FROM sage.findings WHERE id=$1`, id).Scan(&oid)
	if err != nil || id != old || count != 1 || oid != "401" {
		t.Fatalf("failed change rewrote old row %d: %d %d %s %v", old, id, count, oid, err)
	}
}

func TestObservedIndexReusedName(t *testing.T) {
	const definition = "CREATE INDEX ix_same ON public.orders (id) INCLUDE (payload)"
	pool := partitionDB(t, "observed_same", "CREATE TABLE public.orders (id int, payload text)",
		"INSERT INTO public.orders SELECT g, repeat('a',448) FROM generate_series(1,24576) g",
		definition)
	cfg := wraparoundDBConfig()
	cfg.Analyzer.UnusedIndexWindowDays = 7
	observe := func() Finding {
		t.Helper()
		assertUnusedIndexBytes(t, pool, "ix_same")
		s := collectOneSnapshot(t, pool, cfg)
		now := dbNow(t, pool)
		e := resetExtras(time.Time{}, &now)
		if got := ruleUnusedIndexes(s, nil, cfg, e); len(got) != 0 {
			t.Fatalf("first sample: %+v", got)
		}
		now = now.Add(8 * day)
		got := ruleUnusedIndexes(s, nil, cfg, e)
		if len(got) != 1 || got[0].ObjectIdentifier != "public.ix_same" {
			t.Fatalf("want one standalone index, found %+v", got)
		}
		checkCatalogObservation(t, pool, got[0], false)
		return got[0]
	}
	first := observe()
	prior, _ := saveObserved(t, pool, first)
	_, err := pool.Exec(t.Context(), "ALTER INDEX public.ix_same RENAME TO ix_old; "+
		"DROP INDEX public.ix_old; "+definition)
	if err != nil {
		t.Fatal(err)
	}
	second := observe()
	id, count := saveObserved(t, pool, second)
	if first.RecommendedSQL != second.RecommendedSQL || first.RollbackSQL != second.RollbackSQL ||
		first.Detail["drop_index_oid"] == second.Detail["drop_index_oid"] ||
		id == prior || count != 1 {
		t.Fatalf("reused name: row %d %+v then row %d count %d %+v", prior, first, id, count, second)
	}
}
