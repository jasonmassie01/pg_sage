package autonomy

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/ledger"
	"github.com/pg-sage/sidecar/internal/schemaguard"
)

// Neither a blocked nor an idle FK table is routed by the guard.
// fkScopedDetector returns the missing-FK-index invariants of one schema,
// so other tests' tables do not join the scan.
type fkScopedDetector struct {
	detector postgresSchemaDetector
	schema   string
}

func (d fkScopedDetector) Detect(ctx context.Context) ([]schemaguard.Invariant, error) {
	items, err := d.detector.detectMissingFKIndexes(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]schemaguard.Invariant, 0, len(items))
	for _, item := range items {
		if item.Schema == d.schema {
			result = append(result, item)
		}
	}
	return result, nil
}

func createRouteFailureFixture(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	schemaName := fmt.Sprintf("mig08_%d", time.Now().UnixNano())
	statements := []string{"CREATE SCHEMA " + schemaName,
		"CREATE TABLE " + schemaName + ".parent (id bigint PRIMARY KEY)"}
	for _, table := range []string{"a_hot", "b_cold", "c_cold"} {
		statements = append(statements, "CREATE TABLE "+schemaName+"."+table+
			" (id bigint PRIMARY KEY, parent_id bigint REFERENCES "+schemaName+
			".parent(id))")
	}
	execAll(t, pool, statements...)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE")
	})
	return schemaName
}

// holdAccessExclusive keeps table locked until the test ends.
func holdAccessExclusive(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock holder: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, "LOCK TABLE "+table+" IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatalf("lock %s: %v", table, err)
	}
}

func schemaGuardRowsFor(t *testing.T, pool *pgxpool.Pool, identity string) int {
	t.Helper()
	var count int
	err := pool.QueryRow(context.Background(), `SELECT count(*) FROM sage.decision
		WHERE feature = 'schema_guard' AND evidence->>'invariant_key' = $1`,
		identity).Scan(&count)
	if err != nil {
		t.Fatalf("count schema guard rows: %v", err)
	}
	return count
}

func TestBlockedFKIndexAndIdleTablesAreRecordedOnceWithoutDDL(t *testing.T) {
	pool := requireAutonomyDB(t)
	ctx := context.Background()
	schemaName := createRouteFailureFixture(t, pool)
	detector := fkScopedDetector{newPostgresSchemaDetector(pool, nil), schemaName}
	detected, err := detector.Detect(ctx)
	if err != nil || len(detected) != 3 {
		t.Fatalf("detected %d FK invariants (err %v), want 3", len(detected), err)
	}
	hot := schemaName + ".a_hot"
	var identity string
	for _, item := range detected {
		if item.Target() == hot {
			identity = schemaguard.InvariantIdentity(item)
		}
	}
	holdAccessExclusive(t, pool, hot)

	policyConfig := schemaguard.DefaultPolicy()
	policyConfig.AllowRetentionApply = true
	custodian := schemaguard.NewCustodian(detector, postgresSchemaContractSource{pool},
		postgresSchemaHistorySource{pool}, schemaRemediationRouter{},
		schemaDecisionRecorder{ledger.NewService(ledger.NewPostgresRepository(pool))},
		policyConfig)
	for cycle := 1; cycle <= 3; cycle++ {
		result, err := custodian.Scan(ctx)
		if err != nil || result.Routed != 0 || result.Detected != 3 {
			t.Fatalf("cycle %d: scan=%+v err=%v", cycle, result, err)
		}
	}
	if n := schemaGuardRowsFor(t, pool, identity); n != 1 {
		t.Fatalf("blocked identity has %d ledger rows after 3 cycles, want 1", n)
	}
	for _, item := range detected {
		if n := schemaGuardRowsFor(t, pool, schemaguard.InvariantIdentity(item)); n != 1 {
			t.Fatalf("%s ledger rows=%d, want 1", item.Target(), n)
		}
		requireNoFKIndex(t, pool, schemaName, item.Table)
	}
}

func requireNoFKIndex(t *testing.T, pool *pgxpool.Pool, schemaName, table string) {
	t.Helper()
	var count int
	err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_index i
		JOIN pg_class c ON c.oid = i.indrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relname = $2 AND NOT i.indisprimary AND i.indisvalid`,
		schemaName, table).Scan(&count)
	if err != nil {
		t.Fatalf("read %s indexes: %v", table, err)
	}
	if count != 0 {
		t.Fatalf("%s.%s has %d valid FK indexes, want none", schemaName, table, count)
	}
}
