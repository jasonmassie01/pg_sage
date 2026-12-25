//go:build integration

package rolework_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/rolework"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
)

// Redirect extension discovery only. SQL, role identity, settings and the
// 24-hour rollups run in PostgreSQL. No real 10 GiB spill or server reset.
type fixtureStats struct{ pgx.Tx }

func (q fixtureStats) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "FROM pg_catalog.pg_extension e") {
		return q.Tx.QueryRow(ctx, "SELECT 'pg_temp'::text, ''::text, ''::text")
	}
	return q.Tx.QueryRow(ctx, sql, args...)
}

const fixtureRole = "proof_spill_role"
const fixtureRAM = 1 << 43

const fixtureSetup = `
CREATE ROLE proof_spill_role LOGIN CONNECTION LIMIT 0;
CREATE TEMP TABLE role_counters AS
 SELECT d.oid AS dbid, r.oid AS userid, 87654::bigint AS queryid, 17::bigint AS calls,
        10737418240 / current_setting('block_size')::bigint AS temp_blks_written
 FROM pg_roles r, pg_database d
 WHERE r.rolname='proof_spill_role' AND d.datname=current_database();
CREATE FUNCTION pg_temp.pg_stat_statements(boolean) RETURNS SETOF pg_temp.role_counters
 LANGUAGE sql AS 'SELECT * FROM pg_temp.role_counters';
CREATE TEMP TABLE pg_stat_statements_info AS
 SELECT now() - interval '2 days' AS stats_reset, 0::bigint AS dealloc;
INSERT INTO sage.query_rollup_coverage(hour,sampled_exec_ms,sampled_queryids,
 epoch_breaks,dealloc_delta,snapshots,epoch_source)
 SELECT date_trunc('hour',now(),'UTC')-h*interval '1 hour',60000,1,0,0,4,'recorded'
 FROM generate_series(1,24) h;
INSERT INTO sage.query_rollup_hourly(queryid,hour,calls,exec_ms,rows,shared_blks_hit,
 shared_blks_read,temp_blks_read,temp_blks_written,epoch_break,pairs)
 SELECT queryid,date_trunc('hour',now(),'UTC')-interval '1 hour',
 calls,60000,1,1,0,0,temp_blks_written,false,3 FROM pg_temp.role_counters`

// The role exists only in this uncommitted transaction. No session can
// connect as it. No concurrent readers share this one-session fixture.
func spillFixture(t *testing.T) (fixtureStats, string) {
	t.Helper()
	ctx := t.Context()
	db, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "spill_proof"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := schema.Bootstrap(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := schema.MigrateConfigSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	testdb.LockAgentRoles(t)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil {
			t.Error(err)
		}
	})
	var name string
	if err := tx.QueryRow(ctx, "SELECT current_database()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, fixtureSetup); err != nil {
		t.Fatal(err)
	}
	initial := rolework.Proposal{Sample: rolework.Sample{Database: name, Role: fixtureRole}, MB: 1}
	if _, err := tx.Exec(ctx, initial.Statement()); err != nil {
		t.Fatal(err)
	}
	return fixtureStats{tx}, name
}

func TestDailyRoleReadAndMeasuredUndo(t *testing.T) {
	q, name := spillFixture(t)
	ctx := t.Context()
	p, ok, err := rolework.Read(ctx, q, fixtureRAM, 64)
	if err != nil || !ok || p.Database != name || p.Role != fixtureRole || p.OID == 0 ||
		p.Prior == nil || *p.Prior != "1MB" || p.PriorKB != 1024 || p.MB != 64 ||
		p.Calls != 17 || p.Bytes != 10<<30 || !slices.Equal(p.Queries, []int64{87654}) {
		t.Fatalf("measured promotion %+v ok=%v err=%v", p, ok, err)
	}
	f := analyzer.MeasuredRoleMemory(p)
	if f.Detail[analyzer.DetailApprovalRequired] == nil {
		t.Fatal("role default bypasses approval")
	}
	proof.Check(t, executor.ActionTypeRoleMemory, f.RecommendedSQL, f.RollbackSQL)
	for _, step := range []struct{ sql, value string }{
		{f.RecommendedSQL, "work_mem=64MB"}, {f.RollbackSQL, "work_mem=1MB"},
	} {
		if _, err := q.Exec(ctx, step.sql); err != nil {
			t.Fatal(err)
		}
		var value string
		err := q.QueryRow(ctx, `SELECT setconfig[1] FROM pg_db_role_setting
         WHERE setrole=$1::bigint::oid AND setdatabase=(SELECT oid FROM pg_database
         WHERE datname=current_database())`, p.OID).Scan(&value)
		if err != nil || value != step.value {
			t.Fatalf("%s got %q err=%v", step.sql, value, err)
		}
	}
	if _, err := q.Exec(ctx, "UPDATE pg_temp.role_counters SET calls=calls+5"); err != nil {
		t.Fatal(err)
	}
	now, err := rolework.Observe(ctx, q, p.OID, p.Queries)
	if err != nil || now["calls"] != 22 || now["bytes"] != 10<<30 ||
		now["role"] != float64(p.OID) || now["epoch"] != float64(p.Epoch) {
		t.Fatalf("observed %v err=%v", now, err)
	}
}

func TestDailyRoleAbstainsOnAmbiguousEvidence(t *testing.T) {
	q, _ := spillFixture(t)
	ctx := t.Context()
	for _, invalidate := range []string{
		"UPDATE sage.query_rollup_coverage SET epoch_breaks=1",
		"UPDATE sage.query_rollup_coverage SET dealloc_delta=NULL",
		"DELETE FROM sage.query_rollup_coverage WHERE hour=" +
			"(SELECT min(hour) FROM sage.query_rollup_coverage)",
		"UPDATE pg_temp.pg_stat_statements_info SET stats_reset=now()",
		"UPDATE pg_temp.role_counters SET calls=calls-1",
		`INSERT INTO pg_temp.role_counters SELECT dbid,(SELECT oid FROM pg_roles
         WHERE rolname=session_user),queryid,calls,temp_blks_written FROM pg_temp.role_counters`,
	} {
		if _, err := q.Exec(ctx, "SAVEPOINT bad"); err != nil {
			t.Fatal(err)
		}
		if _, err := q.Exec(ctx, invalidate); err != nil {
			t.Fatal(err)
		}
		if p, ok, err := rolework.Read(ctx, q, fixtureRAM, 64); err != nil || ok || p.MB != 0 {
			t.Fatalf("%s: unsafe recommendation %+v err=%v", invalidate, p, err)
		}
		if _, err := q.Exec(ctx, "ROLLBACK TO SAVEPOINT bad"); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := rolework.Read(ctx, q, fixtureRAM, 64); err != nil || !ok {
		t.Fatalf("could not re-establish positive control: %v %v", ok, err)
	}
	if _, err := rolework.Observe(ctx, q, 0, []int64{13}); err == nil {
		t.Fatal("missing statements became zero counters")
	}
}
