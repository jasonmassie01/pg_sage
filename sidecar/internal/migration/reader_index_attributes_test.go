package migration

import "testing"

// A successful command tag alone cannot show which columns ended up in
// the index. Check the real index shape, its live state and the target row.
func TestReaderIndexRepeatedAttribute(t *testing.T) {
	ctx, pool := readerEightPool(t)
	const sql = "CREATE INDEX CONCURRENTLY payload ON app.orders(id) INCLUDE (id)"
	r, err := Review(ctx, pool, sql, ReviewOptions{})
	if err != nil || len(r.Statements) != 1 || r.ExitCode() != 0 {
		t.Fatalf("lost valid repeated column: %+v %v", r, err)
	}
	mustExecAll(t, ctx, pool, sql)
	var keys string
	var n, payload, count int
	var valid bool
	err = pool.QueryRow(ctx, `SELECT i.indkey::text, i.indnkeyatts,
        i.indnatts - i.indnkeyatts, (SELECT count(*) FROM app.orders),
        i.indisvalid AND i.indisready AND i.indislive
        FROM pg_catalog.pg_index i
        WHERE i.indrelid='app.orders'::regclass AND i.indexrelid='app.payload'::regclass`).
		Scan(&keys, &n, &payload, &count, &valid)
	t.Logf("keys=%q nkey=%d payload=%d count=%d live=%t", keys, n, payload, count, valid)
	if err != nil || keys != "1 1" || n != 1 || payload != 1 || count != 1 || !valid {
		t.Fatalf("index attributes or rows differ: %v", err)
	}
}
