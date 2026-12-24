package trigger

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
)

// A missing base cannot be counted as a measurement. Keep UTC boundaries,
// the daily maximum, and the value reconstructed from a real delta. This
// read-only aggregate has no shared Go state or persistent side effects.
func TestDailySizesFullDeltaAndExpiredBase(t *testing.T) {
	pool, ctx := livePool(t, "sizehistory")
	start := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -3)
	end := start.AddDate(0, 0, 2)
	var base int64
	err := pool.QueryRow(ctx, `INSERT INTO sage.snapshots (collected_at, category, data)
		VALUES ($1, 'system', '{"db_size_bytes":121}') RETURNING id`, start).Scan(&base)
	if err != nil {
		t.Fatalf("insert keyframe: %v", err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO sage.snapshots (collected_at, category, data, base_id)
		VALUES ($1::timestamptz + interval '20 hours', 'system', '{"db_size_bytes":88}', NULL),
		       ($2::timestamptz - interval '1 us', 'system', '{"w":1,"n":1}', $3::bigint),
		       ($2::timestamptz - interval '2 hours', 'system', '{"db_size_bytes":888}', -1),
		       ($2::timestamptz - interval '1 hour', 'system', '{}', NULL),
		       ($2, 'system', '{"db_size_bytes":999}', NULL)`, start, end, base)
	if err != nil {
		t.Fatalf("insert measurements: %v", err)
	}
	rows, err := histstore.Resolve(pool).Query(ctx, sizesSQL, start, end)
	if err != nil {
		t.Fatalf("read daily sizes: %v", err)
	}
	defer rows.Close()
	for _, day := range []time.Time{start, start.AddDate(0, 0, 1)} {
		var at time.Time
		var bytes int64
		if !rows.Next() {
			t.Fatalf("missing daily maximum on %v: %v", day, rows.Err())
		}
		if err := rows.Scan(&at, &bytes); err != nil || !at.Equal(day) || bytes != 121 {
			t.Fatalf("want %v and 121 bytes, got %v and %d (%v)", day, at, bytes, err)
		}
	}
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("unexpected extra day or error: %v", rows.Err())
	}
}
