//go:build integration

package producercontract

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
)

// These contracts exercise operator-reviewed changes on isolated objects.
// The stats deltas are synthetic where collecting them would take days.
func TestProducerAutovacuumPreservesTableOverride(t *testing.T) {
	db, e := plant(t)
	ctx := t.Context()
	_, err := db.Exec(ctx, `ALTER TABLE public.other SET
 (autovacuum_enabled=true, autovacuum_vacuum_scale_factor=0.25)`)
	if err != nil {
		t.Fatal(err)
	}
	row := collector.TableStats{SchemaName: "public", RelName: "other", NLiveTup: 1200000, NTupUpd: 1300000}
	err = db.QueryRow(ctx, `SELECT oid,reloptions FROM pg_class WHERE oid='public.other'::regclass`).
		Scan(&row.RelID, &row.Reloptions)
	if err != nil {
		t.Fatal(err)
	}
	f := emitted(t, "autovacuum_tuning", "set_table_autovacuum",
		&collector.Snapshot{Tables: []collector.TableStats{row}})
	if !strings.Contains(f.RollbackSQL, "0.25") {
		t.Fatal("lost the prior override", f.RollbackSQL)
	}
	id := save(t, db, f, f.RecommendedSQL, f.RollbackSQL)
	user := 1
	action, err := e.ExecuteFinding(ctx, id, f.RecommendedSQL,
		"ALTER TABLE public.other RESET (autovacuum_vacuum_scale_factor);", &user)
	if action != 0 || !errors.Is(err, executor.ErrFindingUndo) {
		t.Fatal("accepted different undo", action, err)
	}
	action, err = e.ExecuteFinding(ctx, id, f.RecommendedSQL, f.RollbackSQL, &user)
	if err != nil || action <= 0 {
		t.Fatal("not executed", action, err)
	}
	factor := func() float64 {
		var n float64
		err := db.QueryRow(ctx, `SELECT option_value::float8 FROM pg_class,
 LATERAL pg_options_to_table(reloptions) WHERE oid='public.other'::regclass
 AND option_name='autovacuum_vacuum_scale_factor'`).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := factor(); got != .05 {
		t.Fatal(got)
	}
	if _, err = db.Exec(ctx, f.RollbackSQL); err != nil || factor() != .25 {
		t.Fatal("restore", err)
	}
}

func TestProducerIndexBloatRebuildsOnlyObservedIndex(t *testing.T) {
	db, e := plant(t)
	ctx := t.Context()
	_, err := db.Exec(ctx, "CREATE INDEX by_id ON public.other(id)")
	if err != nil {
		t.Fatal(err)
	}
	ib := collector.IndexBloat{BloatPct: 85, Fillfactor: 90}
	err = db.QueryRow(ctx, `SELECT n.nspname,t.relname,c.relname,c.oid,c.relpages,pg_relation_size(c.oid)
 FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_class t ON t.oid=i.indrelid
 JOIN pg_namespace n ON c.relnamespace=n.oid WHERE c.oid='public.by_id'::regclass`).
		Scan(&ib.SchemaName, &ib.RelName, &ib.IndexRelName, &ib.IndexRelID, &ib.RelPages, &ib.IndexBytes)
	if err != nil || ib.RelPages <= 0 {
		t.Fatal(err, ib)
	}
	f := emitted(t, "index_bloat", "reindex_concurrently",
		&collector.Snapshot{IndexBloat: []collector.IndexBloat{ib}})
	if f.ActionRisk != "moderate" || f.ObjectIdentifier != "public.by_id" {
		t.Fatal(f)
	}
	id := save(t, db, f, f.RecommendedSQL, "")
	user := 1
	action, err := e.ExecuteFinding(ctx, id, f.RecommendedSQL, "", &user)
	if err != nil || action <= 0 {
		t.Fatal(action, err)
	}
	var ok bool
	err = db.QueryRow(ctx, `SELECT indexrelid<>$1 AND indrelid='public.other'::regclass
 AND indisvalid AND indisready FROM pg_index WHERE indexrelid='public.by_id'::regclass`,
		ib.IndexRelID).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("did not get an online replacement", err)
	}
}

func TestProducerNeverDropsFromStaleUsageEvidence(t *testing.T) {
	db, e := plant(t)
	ctx := t.Context()
	if _, err := db.Exec(ctx, "CREATE INDEX drop_idx ON public.other(id)"); err != nil {
		t.Fatal(err)
	}
	snap := dropSnapshot(t, db)
	at := time.Now()
	state := &analyzer.RuleExtras{Now: func() time.Time { return at },
		FirstSeen: map[string]time.Time{}, StatsEpoch: at}
	for _, r := range analyzer.AllRules {
		if r.Name != "unused_indexes" {
			continue
		}
		cfg := config.DefaultConfig()
		if got := r.Fn(snap, nil, cfg, state); len(got) != 0 {
			t.Fatalf("first sample offered drop: %v", got)
		}
		at = at.AddDate(0, 0, cfg.Analyzer.UnusedIndexWindowDays+1)
		rows := r.Fn(snap, snap, cfg, state)
		if len(rows) != 1 || executor.ActionTypeForSQL(rows[0].RecommendedSQL) != "drop_unused_index" {
			t.Fatal(rows)
		}
		f := rows[0]
		if err := executor.ValidateExecutorSQL(f.RecommendedSQL); err != nil {
			t.Fatal(err)
		}
		id := save(t, db, f, f.RecommendedSQL, f.RollbackSQL)
		if _, err := db.Exec(ctx, "ALTER INDEX public.drop_idx RENAME TO retained"); err != nil {
			t.Fatal(err)
		}
		user := 1
		action, err := e.ExecuteFinding(ctx, id, f.RecommendedSQL, f.RollbackSQL, &user)
		if action != 0 || !errors.Is(err, executor.ErrUnusedEvidenceBroken) {
			t.Fatal(action, err)
		}
		var same bool
		err = db.QueryRow(ctx, "SELECT 'public.retained'::regclass::oid=$1", snap.Indexes[0].IndexRelID).
			Scan(&same)
		if err != nil || !same {
			t.Fatal("original index disappeared", err)
		}
		return
	}
	t.Fatal("missing unused_indexes")
}

func TestProducerPlanFlipUsesTheAnalyzedTable(t *testing.T) {
	db, e := plant(t)
	ctx := t.Context()
	f := analyzer.ContractFlip("public", "other", time.Now().UTC())
	if f.ObjectIdentifier != "queryid:51" || f.Detail["relation"] != "public.other" ||
		executor.ActionTypeForSQL(f.RecommendedSQL) != "analyze_table" {
		t.Fatal(f)
	}
	if err := executor.ValidateExecutorSQL(f.RecommendedSQL); err != nil {
		t.Fatal(err)
	}
	id := save(t, db, f, f.RecommendedSQL, "")
	user := 1
	action, err := e.ExecuteFinding(ctx, id, f.RecommendedSQL, "", &user)
	if err != nil || action <= 0 {
		t.Fatal(action, err)
	}
	var known bool
	err = db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stats WHERE schemaname='public'
 AND tablename='other' AND attname='id')`).Scan(&known)
	if err != nil || !known {
		t.Fatal("table statistics did not refresh", err)
	}
}
