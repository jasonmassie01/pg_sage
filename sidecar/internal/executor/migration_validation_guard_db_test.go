package executor

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

const validationDDL = `ALTER TABLE "public"."g7_orders" VALIDATE CONSTRAINT "nn"`

// A visible SQL recommendation is not an approval. Even a syntactically valid
// statement on a real pending constraint must not run via the generic paths.
func TestMigrationValidationNeedsBoundApproval(t *testing.T) {
	for _, path := range []string{"manual", "background"} {
		t.Run(path, func(t *testing.T) {
			pool, ctx := isolatedSageDB(t)
			mustExec(t, pool, ctx, "CREATE TABLE public.g7_orders(v integer)")
			var v int
			err := pool.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&v)
			if err != nil {
				t.Fatal(err)
			}
			// Older servers can only supply a lookalike CHECK.
			clause := "CHECK (v IS NOT NULL)"
			if v >= 180000 {
				clause = "NOT NULL v"
			}
			mustExec(t, pool, ctx, "ALTER TABLE public.g7_orders ADD CONSTRAINT nn "+
				clause+" NOT VALID")
			id := concFinding(t, pool, "g7_orders", validationDDL)
			_, err = pool.Exec(ctx, "UPDATE sage.findings SET category='validate_not_null' WHERE id=$1", id)
			if err != nil {
				t.Fatal(err)
			}
			e := concExecutor(t, pool, 800)
			user := 7
			if path == "manual" {
				_, err = e.ExecuteManual(ctx, id, validationDDL, "", &user)
			} else {
				f := analyzer.Finding{Category: "validate_not_null", RecommendedSQL: validationDDL}
				err = e.runFindingSQL(ctx, f, ActionPolicyDecision{})
			}
			var safe bool
			read := pool.QueryRow(ctx, `SELECT NOT convalidated AND
				NOT EXISTS (SELECT FROM sage.execution_attempt WHERE finding_id=$1)
				FROM pg_constraint WHERE conrelid='public.g7_orders'::regclass AND conname='nn'`,
				id).Scan(&safe)
			if err == nil || read != nil || !safe {
				t.Fatalf("%s without approval, safe=%v read=%v execute=%v", path, safe, read, err)
			}
		})
	}
}
