package collector

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The pool owns a disposable database. Only its non-key index is reset.
// Read the documented snapshot JSON just as an older process would.
func TestObjectEpochCatalog(t *testing.T) {
	pool, c := resetEvidencePool(t)
	ctx := context.Background()
	observeFirstScan(t, pool)
	const reset = `SELECT pg_stat_reset_single_table_counters('public.ev_a'::regclass)`
	if _, err := pool.Exec(ctx, reset); err != nil {
		t.Fatal(err)
	}
	const read = `SELECT current_setting('server_version_num')::int,
		(to_jsonb(s)->>'stats_reset')::timestamptz
		FROM pg_stat_user_indexes s WHERE indexrelid='public.ev_a'::regclass`
	var major int
	var stamp *time.Time
	if err := pool.QueryRow(ctx, read).Scan(&major, &stamp); err != nil {
		t.Fatal(err)
	}
	if (major >= 190000) != (stamp != nil) {
		t.Fatalf("catalog base condition: %d, %v", major, stamp)
	}
	rows, err := c.collectIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertObjectResetRows(t, rows, stamp)
}

func assertObjectResetRows(t *testing.T, rows []IndexStats, stamp *time.Time) {
	t.Helper()
	found := map[string]bool{}
	for _, row := range rows {
		if row.RelName != "ev_t" {
			continue
		}
		found[row.IndexRelName] = true
		b, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			t.Fatal(err)
		}
		raw, present := fields["stats_reset"]
		if row.IndexRelName != "ev_a" || stamp == nil {
			if present {
				t.Errorf("invented epoch for %s: %s", row.IndexRelName, raw)
			}
			continue
		}
		var got time.Time
		if !present || json.Unmarshal(raw, &got) != nil || !stamp.Equal(got) {
			t.Errorf("snapshot epoch %s, want %v", raw, stamp)
		}
	}
	if !found["ev_a"] || !found["ev_t_pkey"] {
		t.Fatalf("missing controls: %v", found)
	}
}

// PG19 keeps no object reset time until it has an entry for that relation.
func observeFirstScan(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	const work = `INSERT INTO public.ev_t VALUES(1,100);
		SET enable_seqscan=off;
		SELECT id FROM public.ev_t WHERE a=100;
		RESET enable_seqscan`
	if _, err := pool.Exec(ctx, work); err != nil {
		t.Fatal(err)
	}
	if err := testdb.FlushIdleSessions(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const read = `SELECT idx_scan FROM pg_stat_user_indexes
		WHERE indexrelid='public.ev_a'::regclass`
	end := time.Now().Add(10 * time.Second)
	for {
		var n int64
		if err := pool.QueryRow(ctx, read).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatal("expected a scan before resetting the test index")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
