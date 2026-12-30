package upgradecheck

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Only the report table and index from schema/upgrade_briefs_migration.go.
// Commit the fixture before the store opens its own transactions.
func saved19DB(t *testing.T) liveDB {
	t.Helper()
	return saved19Schema(t, newDB(t, ""))
}

func saved19Schema(t *testing.T, d liveDB) liveDB {
	t.Helper()
	err := pgx.BeginFunc(d.ctx, d.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(d.ctx, `
SET LOCAL lock_timeout = '5s';
CREATE SCHEMA sage;
CREATE TABLE sage.upgrade_briefs (
    id           bigserial PRIMARY KEY,
    database     text NOT NULL CHECK (length(database) BETWEEN 1 AND 200),
    target_major integer NOT NULL CHECK (target_major BETWEEN 1 AND 1000),
    built_at     timestamptz NOT NULL DEFAULT now(),
    brief        jsonb NOT NULL,
    hash         text NOT NULL CHECK (hash ~ '^[0-9a-f]{64}$')
);
CREATE INDEX upgrade_briefs_latest
    ON sage.upgrade_briefs (database, target_major, built_at DESC, id DESC);`)
		return err
	})
	if err != nil {
		t.Fatalf("create report fixture: %v", err)
	}
	return d
}

func saved19First(t *testing.T, d liveDB, b Brief) StoredBrief {
	t.Helper()
	got, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil || !got.Stored || got.ID <= 0 || got.BuiltAt.IsZero() {
		t.Fatalf("first PG19 brief = %+v, %v", got, err)
	}
	saved19Check(t, d, got, b)
	return got
}

// Read by ID to check both the historical row and the current one.
func saved19Check(t *testing.T, d liveDB, row StoredBrief, want Brief) {
	t.Helper()
	var db, hash string
	var target int
	var stamp time.Time
	var b Brief
	var share QueryTimeSection
	var report *RehearsalReport
	err := d.pool.QueryRow(d.ctx, `SELECT database, target_major, hash, built_at,
        brief, brief->'query_time_share', brief->'rehearsal'
        FROM sage.upgrade_briefs WHERE id = $1`, row.ID).
		Scan(&db, &target, &hash, &stamp, &b, &share, &report)
	if err != nil {
		t.Fatalf("read brief %d: %v", row.ID, err)
	}
	if db != d.name || target != 19 || hash != want.Hash || row.Hash != hash ||
		!row.BuiltAt.Equal(stamp) || !reflect.DeepEqual(b, want) ||
		!reflect.DeepEqual(share, want.QueryTime) || !reflect.DeepEqual(report, want.Rehearsal) ||
		!reflect.DeepEqual(row.Rehearsal, want.Rehearsal) {
		t.Fatalf("row %d = %s PG%d %s %v %+v, returned %+v, want %+v",
			row.ID, db, target, hash, stamp, b, row, want)
	}
}

func saved19Share(table string, id int64) QueryTimeSection {
	return QueryTimeSection{
		Section: Section{State: SectionKnown}, Total: 1,
		Items: []TableShare{{Table: table, Share: 0.75, QueryIDs: []int64{id}}},
	}
}

func TestPG19SavedBriefRefresh(t *testing.T) {
	d := saved19DB(t)
	b := sampleBrief(d.name, 19)
	b.BuiltAt = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	b.QueryTime = saved19Share("public.orders", 11)
	first := saved19First(t, d, b)
	newer := saved19Share("public.products", 12)
	newer.Items[0].Share = 0.25
	empty := QueryTimeSection{Section: Section{State: SectionKnown}, Items: []TableShare{}}
	unknown := saved19Share("public.incomplete", 13)
	unknown.State = SectionUnknown
	want := b
	for i, q := range []QueryTimeSection{b.QueryTime, newer, empty, unknown} {
		b.QueryTime = q
		if i > 0 {
			b.BuiltAt = b.BuiltAt.Add(time.Hour)
			want.QueryTime = newer
		}
		b.Hash = briefHash(b)
		got, err := StoreBrief(d.ctx, d.pool, b)
		if err != nil || got.Stored || got.ID != first.ID || !got.BuiltAt.Equal(first.BuiltAt) {
			t.Fatalf("refresh %d returned %+v, %v, want original row %+v", i, got, err, first)
		}
		saved19Check(t, d, got, want)
		if n := briefRows(t, d); n != 1 {
			t.Fatalf("refresh %d left %d rows, want one", i, n)
		}
	}
}

func TestPG19SavedBriefConcurrentStore(t *testing.T) {
	d := saved19DB(t)
	b := sampleBrief(d.name, 19)
	var rows [4]StoredBrief
	var errs [len(rows)]error
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range rows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rows[i], errs[i] = StoreBrief(d.ctx, d.pool, b)
		}()
	}
	close(start)
	wg.Wait()
	inserts := 0
	for i, row := range rows {
		if errs[i] != nil || row.ID <= 0 || row.ID != rows[0].ID || row.BuiltAt.IsZero() ||
			!row.BuiltAt.Equal(rows[0].BuiltAt) || row.Hash != b.Hash || row.Rehearsal != nil {
			t.Fatalf("writer %d: %+v, %v, first result %+v", i, row, errs[i], rows[0])
		}
		if row.Stored {
			inserts++
		}
	}
	if n := briefRows(t, d); inserts != 1 || n != 1 {
		t.Fatalf("%d writers inserted, %d rows, want one of each", inserts, n)
	}
	saved19Check(t, d, rows[0], b)
}

func TestPG19SavedBriefRehearsal(t *testing.T) {
	d := saved19DB(t)
	b := sampleBrief(d.name, 19)
	b.QueryTime = saved19Share("public.orders", 11)
	first := saved19First(t, d, b)
	r := sampleRehearsal(d.name)
	r.TargetMajor = 19
	attached, err := StoreRehearsal(d.ctx, d.pool, b, r)
	if err != nil || attached.Stored || attached.ID != first.ID ||
		!attached.BuiltAt.Equal(first.BuiltAt) {
		t.Fatalf("attach = %+v, %v, want original row %+v", attached, err, first)
	}
	old := b
	old.Rehearsal = &r
	saved19Check(t, d, attached, old)
	same, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil || same.Stored || same.ID != first.ID || !same.BuiltAt.Equal(first.BuiltAt) {
		t.Fatalf("store after rehearsal = %+v, %v, want row %d", same, err, first.ID)
	}
	saved19Check(t, d, same, old)

	b.Method = Logical
	b.Hash = briefHash(b)
	next, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil || !next.Stored || next.ID <= first.ID || next.Hash == first.Hash {
		t.Fatalf("changed brief = %+v, %v, want a new row after %+v", next, err, first)
	}
	b.Rehearsal = &r
	saved19Check(t, d, next, b)

	replacement := r
	replacement.UpgradeSeconds = 90
	updated, err := StoreRehearsal(d.ctx, d.pool, b, replacement)
	if err != nil || updated.Stored || updated.ID != next.ID ||
		!updated.BuiltAt.Equal(next.BuiltAt) {
		t.Fatalf("replace = %+v, %v, want existing row %d", updated, err, next.ID)
	}
	b.Rehearsal = &replacement
	saved19Check(t, d, updated, b)
	saved19Check(t, d, attached, old)
	if n := briefRows(t, d); n != 2 {
		t.Fatalf("found %d briefs, want both revisions", n)
	}
}

func TestPG19SavedBriefInvalid(t *testing.T) {
	d := saved19DB(t)
	b := sampleBrief(d.name, 19)
	b.QueryTime = saved19Share("public.orders", 11)
	first := saved19First(t, d, b)
	got, err := StoreBrief(d.ctx, nil, b)
	if !errors.Is(err, ErrNoPool) || got != (StoredBrief{}) {
		t.Fatalf("nil pool = %+v, %v, want ErrNoPool and no row", got, err)
	}
	blank, zero, short := b, b, b
	blank.Database = ""
	zero.Target.Major = 0
	short.Hash = b.Hash[:63]
	for i, bad := range []Brief{blank, zero, short} {
		got, err := StoreBrief(d.ctx, d.pool, bad)
		if !errors.Is(err, ErrInvalidBrief) || got != (StoredBrief{}) {
			t.Fatalf("bad brief %d = %+v, %v, want ErrInvalidBrief and no row", i, got, err)
		}
	}
	wrongDB := sampleRehearsal("reports")
	wrongDB.TargetMajor = 19
	for i, bad := range []RehearsalReport{wrongDB, sampleRehearsal(d.name)} {
		got, err := StoreRehearsal(d.ctx, d.pool, b, bad)
		if !errors.Is(err, ErrInvalidRehearsal) || got != (StoredBrief{}) {
			t.Fatalf("bad report %d = %+v, %v, want ErrInvalidRehearsal", i, got, err)
		}
	}
	bad := b
	bad.QueryTime = saved19Share("public.incomplete", 12)
	bad.QueryTime.Items[0].Share = math.NaN()
	got, err = StoreBrief(d.ctx, d.pool, bad)
	var valueErr *json.UnsupportedValueError
	if !errors.As(err, &valueErr) || got != (StoredBrief{}) {
		t.Fatalf("invalid share = %+v, %v, want JSON encoding failure and no row", got, err)
	}
	saved19Check(t, d, first, b)
	var n int
	err = d.pool.QueryRow(d.ctx, `SELECT count(*) FROM sage.upgrade_briefs`).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("after refused stores found %d rows, %v, want the original", n, err)
	}
}

// Set dates explicitly so a newer ID can describe an older report.
func saved19Seed(t *testing.T, d liveDB, tx pgx.Tx, b Brief, day int) Brief {
	t.Helper()
	b.BuiltAt = time.Date(2026, 12, day, 8, 0, 0, 0, time.UTC)
	doc, err := json.Marshal(b)
	if err != nil {
		t.Fatalf("encode PG%d brief: %v", b.Target.Major, err)
	}
	_, err = tx.Exec(d.ctx, `INSERT INTO sage.upgrade_briefs
        (database, target_major, hash, built_at, brief) VALUES ($1, $2, $3, $4, $5)`,
		b.Database, b.Target.Major, b.Hash, b.BuiltAt, doc)
	if err != nil {
		t.Fatalf("seed PG%d brief: %v", b.Target.Major, err)
	}
	return b
}

func saved19Read(t *testing.T, d liveDB, tx pgx.Tx, db string, target int, want *Brief) {
	t.Helper()
	got, err := loadBrief(d.ctx, tx, db, target)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("load %s PG%d = %+v, %v, want %+v", db, target, got, err, want)
	}
}

func TestPG19SavedBriefSelection(t *testing.T) {
	d := saved19DB(t)
	err := pgx.BeginFunc(d.ctx, d.pool, func(tx pgx.Tx) error {
		saved19Read(t, d, tx, d.name, 19, nil)
		b18 := saved19Seed(t, d, tx, sampleBrief(d.name, 18), 3)
		b19 := sampleBrief(d.name, 19)
		saved19Seed(t, d, tx, b19, 2)
		b19.Method = Logical
		r := sampleRehearsal(d.name)
		r.TargetMajor = 19
		b19.Rehearsal = &r
		b19.QueryTime = saved19Share("public.orders", 11)
		b19.Hash = briefHash(b19)
		b19 = saved19Seed(t, d, tx, b19, 2)
		saved19Seed(t, d, tx, sampleBrief(d.name, 19), 1)
		other := saved19Seed(t, d, tx, sampleBrief("reports", 19), 4)
		saved19Read(t, d, tx, d.name, 19, &b19)
		saved19Read(t, d, tx, d.name, 17, nil)
		saved19Read(t, d, tx, d.name, 18, &b18)
		saved19Read(t, d, tx, "reports", 19, &other)
		saved19Read(t, d, tx, "missing", 19, nil)

		_, err := tx.Exec(d.ctx, `UPDATE sage.upgrade_briefs
            SET brief = '{"target":{"major":"nineteen"}}'::jsonb
            WHERE database = $1 AND target_major = 19`, d.name)
		if err != nil {
			return err
		}
		got, err := loadBrief(d.ctx, tx, d.name, 19)
		var bad *json.UnmarshalTypeError
		if !errors.As(err, &bad) || got != nil {
			t.Fatalf("unreadable PG19 brief = %+v, %v, want JSON type error", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("saved brief selection: %v", err)
	}
}
