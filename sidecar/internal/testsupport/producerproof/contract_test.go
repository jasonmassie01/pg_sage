package producerproof

import "testing"

// These inspect standalone statements. SQL and catalog effects belong to the producer fixtures.
func TestContractStopsDriftBetweenRenderAndExecution(t *testing.T) {
	t.Parallel()
	const build = "CREATE INDEX CONCURRENTLY shop_idx ON public.shop (id)"
	const drop = "DROP INDEX CONCURRENTLY public.shop_idx"
	const pair = build + "; DROP INDEX CONCURRENTLY public.old_idx"
	const restore = "CREATE INDEX CONCURRENTLY old_idx ON public.shop (key); " + drop
	const analyze = "ANALYZE public.shop"
	for _, v := range []struct {
		kind, sql, undo string
		valid           bool
	}{
		{"create_index_concurrently", build, drop, true},
		{"drop_unused_index", drop, build, true},
		{"analyze_table", analyze, "", true},
		{"replace_index", pair, restore, true},
		{"replace_index", pair, restore + "_wrong", false},
		{"replace_index", pair + "; " + analyze, restore, false},
		{"replace_index", pair, "", false},
		{"vacuum_table", "VACUUM public.shop", "", true},
		{"create_index_concurrently", build, "", false},
		{"create_index_concurrently", build, drop + "_elsewhere", false},
		{"drop_unused_index", drop, "", false},
		{"analyze_table", analyze + ", public.other", "", false},
		{"analyze_table", analyze + " (id)", "", false},
		{"vacuum_table", analyze, "", false},
		{"analyze_table", "", "", false},
		{"alter_database_guc", "ALTER DATABASE shop SET work_mem = '4MB'", "", false},
	} {
		err := check(v.kind, v.sql, v.undo)
		if (err == nil) != v.valid {
			t.Errorf("%s: want valid=%t got %v", v.sql, v.valid, err)
		}
		if v.valid {
			Check(t, v.kind, v.sql, v.undo)
		}
	}
}
