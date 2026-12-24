package schema

import (
	"strings"
	"testing"
)

// Bootstrap owns the schema lock. Concurrent grants use the plan row lock,
// exercised against the migrated table in changeplan.
func TestSelectedActionsUpgrade(t *testing.T) {
	ctx := t.Context()
	pool := freshSchemaPool(t, "bounded_plan_actions")
	if err := Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Exec(ctx, `ALTER TABLE sage.plan_approval DROP COLUMN IF EXISTS action_ordinals;
		DELETE FROM sage.schema_migrations WHERE id='ddlPlanActionOrdinals';
		INSERT INTO sage.plan (goal, scope, origin, status, plan_hash, created_by)
		VALUES ('test', '{}', 'person', 'approved', repeat('f', 64), 'fixture');
		INSERT INTO sage.plan_approval(plan_id, plan_hash, approver_user_id, mode, via)
		SELECT id, plan_hash, 7, 'step', 'ui' FROM sage.plan WHERE goal='test'`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := Bootstrap(ctx, pool); err != nil {
			t.Fatal(err)
		}
		var old bool
		err := pool.QueryRow(ctx, `SELECT mode='step' AND action_ordinals IS NULL
			FROM sage.plan_approval WHERE plan_hash=repeat('f', 64)`).Scan(&old)
		if err != nil || !old {
			t.Fatalf("a prior step decision gained authority: %t %v", old, err)
		}
	}
	last := pinnedMigration(t, 210, "ddlPlanActionOrdinals")
	if last.name != "ddlPlanActionOrdinals" || !strings.Contains(last.sql, "SET LOCAL lock_timeout") {
		t.Fatal("missing bounded, append-only approval upgrade")
	}
	if _, err = pool.Exec(ctx, last.sql); err != nil {
		t.Fatalf("retry of the isolated step: %v", err)
	}
}
