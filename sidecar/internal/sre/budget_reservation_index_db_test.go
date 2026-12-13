package sre

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testsupport/perfgate"
)

// v2.6.1: sage.sre_budget_reservations had no index on its investigation,
// so the held-budget anti-join of the retention purge and the foreign
// key's check on each purged investigation read the whole table. With
// 200,000 analyzed reservations over 6,000 investigations, both must reach
// the rows through idx_sre_budget_investigation.
// No concurrent-access test: the plans read catalog statistics only.

const reservationsPerInvestigation = 34

// seedReservations gives every investigation of scope its reservations,
// most settled and a few still held, and analyzes the table.
func seedReservations(t *testing.T, pool *pgxpool.Pool, scope Scope) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO sage.sre_budget_reservations
		(deployment_id, database_id, id, investigation_id, utc_day, caller_kind,
		 request_key, state, input_reserved, output_reserved, input_used, output_used)
		SELECT i.deployment_id, i.database_id, gen_random_uuid(), i.id, current_date,
		       'investigation', 'req-' || g,
		       CASE WHEN g = 1 THEN 'reserved' ELSE 'settled' END, 10, 10,
		       CASE WHEN g = 1 THEN NULL ELSE 5 END, CASE WHEN g = 1 THEN NULL ELSE 5 END
		FROM sage.sre_investigations i, generate_series(1, $3::int) g
		WHERE i.deployment_id = $1 AND i.database_id = $2`,
		string(scope.DeploymentID), string(scope.DatabaseID),
		reservationsPerInvestigation); err != nil {
		t.Fatalf("seed reservations: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM sage.sre_budget_reservations
			WHERE deployment_id = $1 AND database_id = $2`,
			string(scope.DeploymentID), string(scope.DatabaseID))
	})
	if _, err := pool.Exec(ctx, "ANALYZE sage.sre_budget_reservations"); err != nil {
		t.Fatalf("analyze reservations: %v", err)
	}
}

func TestHeldBudgetReadsReservationsThroughTheInvestigationIndex(t *testing.T) {
	st, pool, ctx := liveStore(t, DefaultLimits())
	scope := testScope(t, ctx, st)
	seedListHistory(t, pool, scope)
	seedReservations(t, pool, scope)

	// The purge's read, as a generic plan (PostgreSQL 16+).
	plans, err := perfgate.ExplainStatements(ctx, pool, []perfgate.Statement{
		{Query: agedIDsSQL(keepHeldBudget)}})
	switch {
	case errors.Is(err, perfgate.ErrGenericPlanUnsupported):
		t.Logf("generic plans unsupported here: %v", err)
	case err != nil:
		t.Fatal(err)
	default:
		if len(plans) != 1 {
			t.Fatalf("held-budget read: got %d plans, want 1", len(plans))
		}
		if plans[0].Err != "" {
			t.Fatalf("held-budget read: EXPLAIN failed: %s", plans[0].Err)
		}
		for _, s := range plans[0].SeqScans {
			if s.Relation == "sre_budget_reservations" {
				t.Errorf("held-budget read seq-scans the reservations: %v", plans[0].SeqScans)
			}
		}
	}

	// The foreign key's check when one investigation is purged, on every
	// version: one investigation's rows, by index.
	var invID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM sage.sre_investigations
		WHERE deployment_id = $1 AND database_id = $2 LIMIT 1`,
		string(scope.DeploymentID), string(scope.DatabaseID)).Scan(&invID); err != nil {
		t.Fatalf("pick an investigation: %v", err)
	}
	plan := explainText(t, pool, `EXPLAIN SELECT 1 FROM sage.sre_budget_reservations
		WHERE deployment_id = $1 AND database_id = $2 AND investigation_id = $3`,
		string(scope.DeploymentID), string(scope.DatabaseID), invID)
	if !strings.Contains(plan, "idx_sre_budget_investigation") ||
		strings.Contains(plan, "Seq Scan") {
		t.Errorf("one investigation's reservations are not read by its index:\n%s", plan)
	}
}

// explainText returns the text plan of an EXPLAIN statement.
func explainText(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) string {
	t.Helper()
	rows, err := pool.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("explain row: %v", err)
		}
		b.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain rows: %v", err)
	}
	return b.String()
}
