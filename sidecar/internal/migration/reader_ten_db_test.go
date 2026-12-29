package migration

import "testing"

// The refresh holds its lock until commit. A separate reader must still run
// while a second refresh waits. The two sessions have independent time bounds.
func TestReaderTenLiveRefresh(t *testing.T) {
	ctx, pool := readerEightPool(t)
	mustExecAll(t, ctx, pool, "CREATE MATERIALIZED VIEW app.mv AS SELECT 1 AS id",
		"CREATE UNIQUE INDEX mv_key ON app.mv(id)")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer readerEightRollback(t, ctx, tx)
	if _, err = tx.Exec(ctx, nineMat); err != nil {
		t.Fatal(err)
	}
	var mode string
	err = tx.QueryRow(ctx, "SELECT mode FROM pg_catalog.pg_locks "+
		"WHERE pid=pg_backend_pid() AND relation='app.mv'::regclass "+
		"AND granted AND mode='ExclusiveLock'").Scan(&mode)
	if err != nil || mode != "ExclusiveLock" {
		t.Fatalf("concurrent refresh lock %q: %v", mode, err)
	}
	other, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer readerEightRollback(t, ctx, other)
	if _, err = other.Exec(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = other.QueryRow(ctx, "SELECT id FROM app.mv").Scan(&n); err != nil || n != 1 {
		t.Fatalf("ordinary read during refresh: %d %v", n, err)
	}
	_, err = other.Exec(ctx, nineMat)
	requireNineRejected(t, err, "55P03")
}

func TestReaderTenLiveGeneration(t *testing.T) {
	ctx, pool := readerEightPool(t)
	v, err := reviewVersion(ctx, pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustExecAll(t, ctx, pool, "CREATE TABLE app.lines(qty int, price int, "+
		"total int GENERATED ALWAYS AS (qty + price) STORED)",
		"INSERT INTO app.lines(qty,price) VALUES(6,7)")
	read := func(want int) uint32 {
		t.Helper()
		var file uint32
		var total int
		err := pool.QueryRow(ctx, "SELECT pg_relation_filenode('app.lines'), total "+
			"FROM app.lines").Scan(&file, &total)
		if err != nil || total != want || file == 0 {
			t.Fatalf("file %d total %d want %d: %v", file, total, want, err)
		}
		return file
	}
	before := read(13)
	const add = "ALTER TABLE app.lines ADD COLUMN sample float8 GENERATED ALWAYS AS "
	_, err = pool.Exec(ctx, add+"(random()) STORED")
	requireNineRejected(t, err, "42P17")
	if v < 170000 {
		_, err = pool.Exec(ctx, tenChange)
		requireNineRejected(t, err, "42601")
		if read(13) != before {
			t.Fatal("unsupported expression change rewrote existing data")
		}
		return
	}
	readerEightHold(t, ctx, pool, readerEightLock{tenChange, "app.lines",
		"AccessExclusiveLock", "SELECT * FROM app.lines", lockAccessExclusive})
	mustExecAll(t, ctx, pool, tenChange)
	if read(42) == before {
		t.Fatal("stored expression change did not rewrite the file")
	}
}

func TestReaderTenLiveSequence(t *testing.T) {
	ctx, pool := readerEightPool(t)
	const create = "CREATE SEQUENCE app.invoice_no CACHE "
	_, err := pool.Exec(ctx, create+"0")
	requireNineRejected(t, err, "22023")
	mustExecAll(t, ctx, pool, create+"1")
	var cache int64
	err = pool.QueryRow(ctx, "SELECT seqcache FROM pg_catalog.pg_sequence "+
		"WHERE seqrelid='app.invoice_no'::regclass").Scan(&cache)
	if err != nil || cache != 1 {
		t.Fatalf("cache %d: %v", cache, err)
	}
}

// Only the single-row fixture is repacked. Database-wide forms are static tests.
func TestReaderTenLiveRepack(t *testing.T) {
	ctx, pool := readerEightPool(t)
	v, err := reviewVersion(ctx, pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{"REPACK (ANALYZE) app.orders", "REPACK (ANALYSE) app.orders",
		"REPACK (CONCURRENTLY OFF) app.orders"} {
		t.Run(sql, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer readerEightRollback(t, ctx, tx)
			file := func() uint32 {
				t.Helper()
				var f uint32
				if err := tx.QueryRow(ctx, "SELECT pg_relation_filenode('app.orders')").Scan(&f); err != nil {
					t.Fatal(err)
				}
				return f
			}
			f := file()
			_, err = tx.Exec(ctx, sql)
			switch {
			case v < 190000:
				requireNineRejected(t, err, "42601")
			case sql == "REPACK (CONCURRENTLY OFF) app.orders":
				if err != nil || f == 0 || file() == f {
					t.Fatalf("expected single-table transaction rewrite: %v", err)
				}
			default:
				requireNineRejected(t, err, "25001")
			}
		})
	}
}
