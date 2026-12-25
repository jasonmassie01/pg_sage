//go:build integration

package advisor_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/advisor"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/executor"
	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
)

func configInverse(t *testing.T, db *pgxpool.Pool, kind string, f analyzer.Finding) string {
	t.Helper()
	undo, err := executor.CaptureUndoForFixture(t.Context(), db, f.RecommendedSQL)
	if err != nil || undo == "" {
		t.Fatalf("capture %s: %q %v", f.RecommendedSQL, undo, err)
	}
	proof.Check(t, kind, f.RecommendedSQL, undo)
	return undo
}

func TestProducerAdvisorCapturePriorPerTableOption(t *testing.T) {
	db := proof.Fixture(t, "CREATE TABLE public.orders(id int) WITH (fillfactor=75)")
	rows := advisor.ConfigRowsForContract("vacuum_tuning", `ALTER TABLE public.orders SET
 (fillfactor=90, autovacuum_vacuum_scale_factor=0.02)`, "", "")
	if len(rows) != 2 {
		t.Fatalf("expected split storage options %+v", rows)
	}
	seen := map[string]bool{}
	for _, f := range rows {
		kind, key := "set_table_autovacuum", "autovacuum_vacuum_scale_factor=0.02"
		if strings.Contains(f.RecommendedSQL, "fillfactor") {
			kind, key = "alter_table", "fillfactor=90"
		}
		if seen[kind] {
			t.Fatalf("duplicate %s", kind)
		}
		seen[kind] = true
		undo := configInverse(t, db, kind, f)
		if kind == "alter_table" && !strings.Contains(undo, "75") {
			t.Fatalf("lost prior value %s", undo)
		}
		read := `SELECT COALESCE('` + key + `'=ANY(reloptions),false)
 FROM pg_class WHERE oid='public.orders'::regclass`
		proof.RoundTrip(t, db, f.RecommendedSQL, undo, read)
	}
}

func TestProducerAdvisorDatabaseScopeAndReset(t *testing.T) {
	db := proof.Fixture(t, "CREATE TABLE public.scope_test(id int)")
	name := db.Config().ConnConfig.Database
	const idle = "idle_in_transaction_session_timeout"
	const check = ` FROM pg_db_role_setting s JOIN pg_database d ON d.oid=s.setdatabase
 WHERE d.datname=current_database() AND s.setrole=0 AND `
	for _, tc := range []struct{ param, sql, platform, read string }{
		{"work_mem", "ALTER SYSTEM SET work_mem='64MB'", "rds",
			"SELECT EXISTS(SELECT" + check + "'work_mem=64MB'=ANY(setconfig))"},
		{idle, "ALTER SYSTEM SET " + idle + "='5min'", "",
			"SELECT EXISTS(SELECT" + check + "'" + idle + "=5min'=ANY(setconfig))"},
		{idle, "ALTER SYSTEM RESET " + idle, "",
			"SELECT NOT EXISTS(SELECT" + check + "'" + idle + "=5min'=ANY(setconfig))"},
	} {
		rows := advisor.ConfigRowsForContract("memory_tuning", tc.sql, tc.platform, name)
		if len(rows) != 1 {
			t.Fatalf("%s: %+v", tc.sql, rows)
		}
		f := rows[0]
		if tc.param == idle && f.Detail[analyzer.DetailApprovalRequired] == nil {
			t.Fatalf("session timeout lacks approval guard %+v", f)
		}
		undo := configInverse(t, db, "alter_database_guc", f)
		proof.RoundTrip(t, db, f.RecommendedSQL, undo, tc.read)
		if strings.Contains(tc.sql, " SET "+idle) {
			if _, err := db.Exec(t.Context(), f.RecommendedSQL); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Server-wide settings are parsed and checked only. A missing WAL window
// and an unscoped timeout must not reach a runnable action.
func TestProducerAdvisorServerSettings(t *testing.T) {
	db := proof.Fixture(t, "SELECT current_database()")
	rows := advisor.WALRowsForContract(true)
	if len(rows) != 1 || rows[0].Detail["max_wal_size_floor_bytes"] == nil {
		t.Fatalf("missing measured WAL floor %+v", rows)
	}
	configInverse(t, db, "alter_system_guc", rows[0])
	for _, advice := range [][]analyzer.Finding{advisor.WALRowsForContract(false),
		advisor.ConfigRowsForContract("memory_tuning",
			"ALTER SYSTEM SET idle_in_transaction_session_timeout='5min'", "", ""),
		advisor.ConfigRowsForContract("memory_tuning", "ALTER SYSTEM SET log_statement='all'", "", "")} {
		if len(advice) != 1 || advice[0].RecommendedSQL != "" || advice[0].RollbackSQL != "" ||
			advice[0].Recommendation == "" {
			t.Fatalf("unsafe advice %+v", advice)
		}
	}
}
