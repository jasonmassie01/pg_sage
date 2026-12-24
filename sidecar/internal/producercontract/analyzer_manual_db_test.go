//go:build integration

package producercontract

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

func TestProducerParentIsAManualPlan(t *testing.T) {
	db, _ := plant(t)
	ctx := t.Context()
	_, err := db.Exec(ctx, `CREATE TABLE public.events(id int) PARTITION BY RANGE(id);
 CREATE TABLE public.events_default PARTITION OF public.events DEFAULT;
 INSERT INTO public.events SELECT generate_series(1,20000);
 ANALYZE public.events_default`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s := &collector.Snapshot{
		Tables: []collector.TableStats{
			{SchemaName: "public", RelName: "events", Relkind: "p", AnalyzeThreshold: 50},
			{SchemaName: "public", RelName: "events_default", Relkind: "r",
				NLiveTup: 20000, ModSinceAnalyze: 900, LastAnalyze: &now}},
		Partitions: []collector.PartitionInfo{{ParentSchema: "public", ParentTable: "events",
			ChildSchema: "public", ChildTable: "events_default"}}}
	for _, r := range analyzer.AllRules {
		if r.Name != "stale_statistics" {
			continue
		}
		rows := r.Fn(s, nil, config.DefaultConfig(), nil)
		if len(rows) != 1 || rows[0].RecommendedSQL != "" || rows[0].ActionRisk != "" {
			t.Fatal("tree was offered to a single-table executor", rows)
		}
		script, _ := rows[0].Detail["manual_sql"].(string)
		if script != `ANALYZE "public"."events";` {
			t.Fatal("wrong parent", script)
		}
		if _, err = db.Exec(ctx, script); err != nil {
			t.Fatal(err)
		}
		var known bool
		err = db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stats WHERE schemaname='public'
 AND tablename='events' AND inherited)`).Scan(&known)
		if err != nil || !known {
			t.Fatal("missing parent statistics", err)
		}
		return
	}
	t.Fatal("missing stale_statistics")
}

func TestProducerIdleAloneNeverOffersTermination(t *testing.T) {
	db, _ := plant(t)
	tx, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	var pid int
	if err = tx.QueryRow(t.Context(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	f := analyzer.ContractIdle(pid)
	if f.Category != "connection_leak" || f.ActionRisk != "" || f.RecommendedSQL != "" ||
		f.Detail["pid"] != pid {
		t.Fatal(f)
	}
	var intact int
	err = tx.QueryRow(t.Context(), "SELECT pg_backend_pid()").Scan(&intact)
	if err != nil || intact != pid {
		t.Fatal("idle transaction lost", err)
	}
}
