//go:build cgo

package migration

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const addValidCheck = "ALTER TABLE review_db.t ADD CONSTRAINT positive CHECK (id > 0)"

// A separate serializable scan has a predicate lock, not a maintenance lock.
// Require both the lock and an actual successful validation while it is held.
func TestValidationCatalogPredicate(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	pool, _ := requireDB(t)
	if _, err := pool.Exec(ctx, addValidCheck); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		t.Fatal(err)
	}
	defer readerEightRollback(t, ctx, tx)
	var rows int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM review_db.t").Scan(&rows); err != nil ||
		rows != 20000 {
		t.Fatalf("scan returned %d rows, %v", rows, err)
	}
	const locks = `SELECT count(*) FROM pg_locks WHERE pid = pg_backend_pid()
		AND relation = 'review_db.t'::regclass AND locktype = 'relation' AND mode = 'SIReadLock'`
	var n int
	if err := tx.QueryRow(ctx, locks).Scan(&n); err != nil || n != 1 {
		t.Fatalf("serializable scan has %d predicate locks, %v", n, err)
	}
	if _, err := pool.Exec(ctx, checkAgain); err != nil {
		t.Fatalf("predicate lock blocked validation: %v", err)
	}
	validationSafe(t, q, checkAgain)
}

// Compare the review in the caller's transaction with that exact transaction's
// outcome. The ordinary catalog reader uses its own short read-only snapshot.
func TestValidationCatalogSession(t *testing.T) {
	ctx, _, _ := reviewFixture(t)
	pool, _ := requireDB(t)
	if _, err := pool.Exec(ctx, addValidCheck); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, setup, code string }{
		{"read-only", "SET TRANSACTION READ ONLY", "25006"},
		{"cursor", "DECLARE probe CURSOR FOR SELECT * FROM review_db.t", "55006"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer readerEightRollback(t, ctx, tx)
			if _, err := tx.Exec(ctx, tc.setup); err != nil {
				t.Fatal(err)
			}
			rep, err := Review(ctx, tx, checkAgain, ReviewOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(ctx, checkAgain)
			requireNineRejected(t, err, tc.code)
			h := onlyHazard(t, rep, "ddl_validate_constraint")
			if rep.ExitCode() != 1 || !strings.Contains(h.Description, tc.name) ||
				h.SafeAlternative == "" {
				t.Errorf("missing %s advice: %+v", tc.name, rep)
			}
		})
	}
}

// Use the acquired connection as the reviewer on that same transaction.
// Native ALTER TABLE can reject even a validated CHECK when other checks wait.
func TestValidationCatalogAcquired(t *testing.T) {
	ctx, _, _ := reviewFixture(t)
	pool, _ := requireDB(t)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	const setup = addValidCheck + `;
		CREATE TABLE review_db.ids (id int PRIMARY KEY);
		INSERT INTO review_db.ids VALUES (20001);
		ALTER TABLE review_db.t ADD CONSTRAINT ref FOREIGN KEY (id)
		  REFERENCES review_db.ids DEFERRABLE INITIALLY DEFERRED NOT VALID`
	if _, err := conn.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ why, query, code string }{
		{"read-only", "SET TRANSACTION READ ONLY", "25006"},
		{"deferred", "INSERT INTO review_db.t (id) VALUES (20001)", "55006"},
	} {
		t.Run(tc.why, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer readerEightRollback(t, ctx, tx)
			if _, err := tx.Exec(ctx, tc.query); err != nil {
				t.Fatal(err)
			}
			rep, err := Review(ctx, conn, checkAgain, ReviewOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(ctx, checkAgain)
			requireNineRejected(t, err, tc.code)
			h := onlyHazard(t, rep, "ddl_validate_constraint")
			if rep.ExitCode() != 1 || !strings.Contains(h.Description, tc.why) ||
				h.SafeAlternative == "" {
				t.Errorf("missing %s advice: %+v", tc.why, rep)
			}
		})
	}
	validationSafe(t, conn, checkAgain)
}
