package collector

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// The pool owns a disposable database. Only its non-key index is reset.
// Read the documented snapshot JSON just as an older process would.
func TestObjectEpochCatalog(t *testing.T) {
	pool, c := resetEvidencePool(t)
	ctx := context.Background()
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
