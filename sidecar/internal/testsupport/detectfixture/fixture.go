//go:build integration

// Package detectfixture plants the detector contract in a private database.
package detectfixture

import (
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

//go:embed fixture.sql
var ddl string

//go:embed expected.json
var expected []byte

type Expected struct {
	Duplicate, Covered                    map[string]string
	Missing, Counter, Cleanup, Statistics []string
	Manual, ReplicaIdentity, RowKey       []string
}

func Plant(t *testing.T) (*pgxpool.Pool, Expected) {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "detect"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var want Expected
	if err := json.Unmarshal(expected, &want); err != nil {
		t.Fatal(err)
	}
	// PG19 can leave nostats.reltuples at -1 after the index build.
	// Publish the loader's live row count before either reader samples it.
	writer, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	if _, err := writer.Exec(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	if err := testdb.FlushStats(ctx, writer.Conn()); err != nil {
		t.Fatalf("publish detector fixture counters: %v", err)
	}
	return pool, want
}
