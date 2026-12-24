//go:build integration

package producerproof

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func Fixture(t *testing.T, setup string) *pgxpool.Pool {
	t.Helper()
	db, err := pgxpool.New(t.Context(), testdb.CreateDatabase(t, "render"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err = db.Exec(t.Context(), setup); err != nil {
		t.Fatal(err)
	}
	return db
}

// Only isolated fixtures with fixed inputs, no user/model text or server settings.
// Verify the before state too so the test cannot pass by observing a previous run.
func RoundTrip(t *testing.T, db *pgxpool.Pool, sql, undo, readback string) {
	t.Helper()
	for i, stmt := range []string{"", sql, undo} {
		if i > 0 {
			if _, err := db.Exec(t.Context(), stmt); err != nil {
				t.Fatalf("stage %d: %v", i, err)
			}
		}
		var active bool
		err := db.QueryRow(t.Context(), readback).Scan(&active)
		if err != nil || active != (i == 1) {
			t.Fatalf("stage %d: active %t, err %v", i, active, err)
		}
	}
}
