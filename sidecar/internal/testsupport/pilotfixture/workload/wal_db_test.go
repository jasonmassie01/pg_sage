//go:build integration

package workload

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/extschema"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// A measured SELECT can generate WAL through page maintenance. Use an INSERT
// here to guarantee a nonzero counter on every supported version. Replay
// must not substitute zero for an increasing, observed cumulative counter.
// The two statements and their samples must be serialized in this private DB.
func TestMeasuredReplayPreservesWAL(t *testing.T) {
	ctx := t.Context()
	pool := testdb.PoolFor(t, testdb.CreateDatabase(t, "pilot_wal"))
	f := &Fixture{Coordinator: &coordinator.Coordinator{Pool: pool}}
	f.exec(t, `CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
 CREATE TABLE public.pilot_wal(k integer)`)
	f.readCounters = f.scopedCounters(t)
	rel, err := extschema.StatementsRel(ctx, pool, "pg_stat_statements")
	if err != nil {
		t.Fatal(err)
	}
	const insert = "INSERT INTO public.pilot_wal(k) VALUES ($1)"
	var prior int64
	for n := 1; n <= 2; n++ {
		f.exec(t, insert, n)
		got := f.sampleStatement(t, insert)
		var wal int64
		err = pool.QueryRow(ctx, `SELECT wal_bytes::bigint FROM `+rel+`
  WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
  AND userid=current_user::regrole AND toplevel AND queryid=$1`, got.QueryID).Scan(&wal)
		if err != nil || wal <= prior || got.WALBytes != wal || got.Calls != int64(n) {
			t.Fatalf("call %d reported WAL %d, want %d after %d: %v", n, got.WALBytes, wal, prior, err)
		}
		prior = wal
	}
}
