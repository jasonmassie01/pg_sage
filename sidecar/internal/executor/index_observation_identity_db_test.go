package executor

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Real disposable database and normal approval path. The analyzer's clean
// window and executor's evidence clock advance together, not the server or
// host. A separate migration reuses the name before approval starts.
func TestIndexObservationIdentity(t *testing.T) {
	f := newIndexDropFixture(t,
		"INSERT INTO public.customers VALUES(1)",
		`INSERT INTO public.orders SELECT i, 1, repeat(i::text,20),i::text
			FROM generate_series(1,155000) i`,
		"CREATE INDEX idx_b ON public.orders(status)")
	before := observedCandidate(t, f)
	if before.IndexBytes < 10<<20 || before.IdxScan != 0 {
		t.Fatalf("invalid control %+v", before)
	}
	now := time.Now().UTC()
	f.e.unusedNow = func() time.Time { return now }
	old := idleObservation(t, f, before, &now)
	if err := analyzer.UpsertFindings(t.Context(), f.pool, []analyzer.Finding{old}); err != nil {
		t.Fatal(err)
	}
	var id int
	err := f.pool.QueryRow(t.Context(), `SELECT id FROM sage.findings
	    WHERE category='unused_index' AND status='open' AND object_identifier='public.idx_b'`).
		Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.pool, t.Context(), "ALTER INDEX public.idx_b RENAME TO idx_status")
	mustExec(t, f.pool, t.Context(), "CREATE INDEX idx_b ON public.orders(code)")
	after := observedCandidate(t, f)
	if after.IndexRelID == before.IndexRelID || after.IndexDef == before.IndexDef || after.IdxScan != 0 {
		t.Fatalf("no change of object: before=%+v after=%+v", before, after)
	}
	user := 1
	action, err := f.e.ExecuteManual(t.Context(), id, old.RecommendedSQL, old.RollbackSQL, &user)
	nameSurvives := f.has(t, "idx_b")
	originalSurvives := f.has(t, "idx_status")
	t.Logf("observed=%d replacement=%d stored_oid=%v action=%d original=%t replacement_live=%t",
		before.IndexRelID, after.IndexRelID, old.Detail["drop_index_oid"], action,
		originalSurvives, nameSurvives)
	if err == nil || action != 0 || !nameSurvives || !originalSurvives {
		t.Fatalf("stale proposal must refuse the replacement before applying DDL: %v", err)
	}
	if current := observedCandidate(t, f); current.IndexRelID != after.IndexRelID {
		t.Fatalf("replacement changed identity from %d to %d", after.IndexRelID, current.IndexRelID)
	}
}

func observedCandidate(t *testing.T, f twinFixture) collector.IndexStats {
	t.Helper()
	var ix collector.IndexStats
	err := f.pool.QueryRow(t.Context(), `SELECT s.schemaname,s.relname,s.indexrelname,
	    s.indexrelid,s.idx_scan,pg_relation_size(s.indexrelid),pg_get_indexdef(s.indexrelid),
	    i.indisvalid,i.indisunique,i.indisprimary FROM pg_stat_user_indexes s
	    JOIN pg_index i ON s.indexrelid=i.indexrelid
	    WHERE s.indexrelid='public.idx_b'::regclass`).
		Scan(&ix.SchemaName, &ix.RelName, &ix.IndexRelName, &ix.IndexRelID, &ix.IdxScan,
			&ix.IndexBytes, &ix.IndexDef, &ix.IsValid, &ix.IsUnique, &ix.IsPrimary)
	if err != nil || !ix.IsValid || ix.IndexRelID == 0 {
		t.Fatalf("read index: %+v %v", ix, err)
	}
	ix.IndexType = "btree"
	return ix
}

func idleObservation(t *testing.T, f twinFixture, ix collector.IndexStats,
	now *time.Time) analyzer.Finding {
	t.Helper()
	cfg := f.e.cfg
	cfg.Analyzer.UnusedIndexWindowDays = 7
	e := &analyzer.RuleExtras{FirstSeen: map[string]time.Time{},
		RecentlyCreated: map[string]time.Time{}, Now: func() time.Time { return *now }}
	s := &collector.Snapshot{Indexes: []collector.IndexStats{ix}}
	s.System.RelationStatsEpoch = *now
	for _, rule := range analyzer.AllRules {
		if rule.Name != "unused_indexes" {
			continue
		}
		if got := rule.Fn(s, nil, cfg, e); len(got) != 0 {
			t.Fatal("no initial warmup")
		}
		*now = now.Add(8 * 24 * time.Hour)
		next := &collector.Snapshot{Indexes: []collector.IndexStats{observedCandidate(t, f)}}
		next.System.RelationStatsEpoch = s.System.RelationStatsEpoch
		got := rule.Fn(next, s, cfg, e)
		if len(got) != 1 || got[0].ObjectIdentifier != "public.idx_b" ||
			got[0].RecommendedSQL == "" || got[0].RollbackSQL != ix.IndexDef+";" {
			t.Fatalf("no matching original recommendation: %+v", got)
		}
		return got[0]
	}
	t.Fatal("missing unused index rule")
	return analyzer.Finding{}
}
