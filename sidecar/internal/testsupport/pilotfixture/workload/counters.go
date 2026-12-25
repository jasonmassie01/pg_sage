//go:build integration

package workload

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/extschema"
)

func (f *Fixture) scopedCounters(t *testing.T) string {
	t.Helper()
	stmts, err := extschema.StatementsRel(t.Context(), f.Pool, "pg_stat_statements")
	if err != nil {
		t.Fatal(err)
	}
	info, err := extschema.StatementsRel(t.Context(), f.Pool, "pg_stat_statements_info")
	if err != nil {
		t.Fatal(err)
	}
	return `SELECT s.queryid,s.query,s.calls,s.rows,s.total_exec_time,s.shared_blks_hit,
  s.shared_blks_read,s.temp_blks_read,s.temp_blks_written,s.wal_bytes::bigint,
  greatest(coalesce(i.stats_reset,'-infinity'::timestamptz),pg_postmaster_start_time())
  FROM ` + stmts + ` s CROSS JOIN ` + info + ` i
  WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
    AND userid=current_user::regrole AND toplevel AND query=$1`
}

func (f *Fixture) sample(t *testing.T) liveSample {
	t.Helper()
	return f.sampleStatement(t, measuredRead)
}

func (f *Fixture) sampleStatement(t *testing.T, statement string) liveSample {
	t.Helper()
	var v liveSample
	err := f.Pool.QueryRow(t.Context(), f.readCounters, statement).
		Scan(&v.QueryID, &v.Query, &v.Calls, &v.Rows, &v.TotalExecTime, &v.SharedBlksHit,
			&v.SharedBlksRead, &v.TempBlksRead, &v.TempBlksWritten, &v.WALBytes, &v.epoch)
	if err != nil || v.QueryID == 0 || v.epoch.IsZero() || v.Rows != v.Calls || v.Calls <= 0 {
		t.Fatalf("missing scoped counter: %+v, %v", v, err)
	}
	return v
}
