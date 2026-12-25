package retention

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// A pressure pass uses one immutable config snapshot. The orchestrator never
// runs two passes at once for the same cleaner.
func TestStoragePressureThrottlesOrdinaryHistoryOnShortCycles(t *testing.T) {
	cfg := config.DefaultConfig()
	if got := pressureBatch(cfg.Analyzer.IntervalSeconds); got != 1000 {
		t.Fatalf("default pressure batch = %d, want 1000", got)
	}
	for seconds, want := range map[int]int{
		-1: 1000, 0: 1000, 1: 128, 15: 128, 60: 128,
		78: 130, 300: 500, 600: 1000, 86400: 1000,
	} {
		cfg.Analyzer.IntervalSeconds = seconds
		cleaner := New(nil, cfg, noopLog)
		ordinary := 0
		for _, rule := range cleaner.pressureRules() {
			if rule.partitioned != nil {
				continue
			}
			ordinary++
			if rule.batch != want || !rule.oldestFirst {
				t.Fatalf("interval %d: %s got %d, oldest first %v, want %d",
					seconds, rule.table, rule.batch, rule.oldestFirst, want)
			}
		}
		if ordinary != 2 {
			t.Fatalf("expected plan and rollup trimming, got %d rules", ordinary)
		}
	}
}

func TestStoragePressureOldestPlansFirstAndOnlyOneBatch(t *testing.T) {
	pool, ctx := requireDB(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Error(err)
		}
	}()
	// Keep this fixture independent of other tests in the same disposable database.
	if _, err := tx.Exec(ctx, "DELETE FROM sage.explain_cache"); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO sage.explain_cache (captured_at,queryid,plan_json,source)
        SELECT now() - make_interval(days => n), n, '{}', 'pressure'
        FROM generate_series(1, 160) n`)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Analyzer.IntervalSeconds = 15
	for _, r := range New(pool, cfg, noopLog).pressureRules() {
		if r.table != "explain_cache" {
			continue
		}
		sql := purgeSQL(r, "sage.explain_cache", r.batch)
		for _, tc := range [][2]int64{{128, 32}, {2, 30}, {0, 30}} {
			want, keep := tc[0], tc[1]
			tag, err := tx.Exec(ctx, sql, r.days)
			if err != nil || tag.RowsAffected() != want {
				t.Fatalf("pressure pass deleted %d rows, want %d: %v", tag.RowsAffected(), want, err)
			}
			var n, oldest int64
			q := "SELECT count(*),max(queryid) FROM sage.explain_cache"
			err = tx.QueryRow(ctx, q).Scan(&n, &oldest)
			if err != nil || n != oldest || oldest != keep {
				t.Fatalf("remaining plans %d, oldest age %d: %v", n, oldest, err)
			}
		}
		return
	}
	t.Fatal("missing explain cache pressure rule")
}
