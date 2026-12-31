package probes

import "testing"

// A real server supplies its own version. Decoding and arithmetic boundaries
// run separately. The test reads one generated database and changes no settings.
func TestLimitDatesServerClockSource(t *testing.T) {
	pool, ctx := livePool(t)
	r := catalogRun(t, ctx, pool, XIDRunwayProbe, Args{})
	row, err := singleRow(r, XIDRunwayProbe)
	if err != nil {
		t.Fatalf("age probe did not return a reading: %v", err)
	}
	var version int64
	const current = "SELECT pg_catalog.current_setting('server_version_num')::int8"
	if err := pool.QueryRow(ctx, current).Scan(&version); err != nil {
		t.Fatalf("read server version: %v", err)
	}
	got, err := intField(row, "server_version_num")
	if err != nil || got != version || got < 140000 {
		t.Fatalf("age sample lacks server version %d: got %d, %v", version, got, err)
	}
	t.Logf("measured warning rules on server %d", got)
}
