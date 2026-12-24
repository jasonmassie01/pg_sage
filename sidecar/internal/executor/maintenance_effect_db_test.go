package executor

import (
	"context"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/store"
)

func TestMaintenanceEffectPhysicalPrior(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	e := concExecutor(t, pool, 5000)
	const setup = `CREATE TABLE public."Hot Table"(a int);
 CREATE INDEX "Hot Index" ON public."Hot Table"(a)`
	mustExec(t, pool, ctx, setup)
	var old []effectTarget
	statements := []string{
		`ANALYZE public."Hot Table"(a)`,
		`VACUUM (FREEZE, ANALYZE) public."Hot Table"`,
		`REINDEX INDEX CONCURRENTLY public."Hot Index"`,
	}
	for _, sql := range statements {
		var meta store.ActionProposalMetadata
		if err := e.pinConfiguration(ctx, sql, &meta); err != nil {
			t.Fatal(err)
		}
		prior := map[string]any{}
		err := e.captureEffectTarget(ctx, sql, prior)
		target, ok := prior["effect_target"].(effectTarget)
		if err != nil || !ok || !target.Present || target.TableOID == 0 ||
			target.digest() == "" || meta.PreconditionHash != target.digest() {
			t.Fatalf("%s prior=%+v hash=%q err=%v", sql, target, meta.PreconditionHash, err)
		}
		old = append(old, target)
	}
	mustExec(t, pool, ctx, `DROP TABLE public."Hot Table";`+setup)
	for i, sql := range statements {
		q := store.QueuedAction{ProposedSQL: sql, PreconditionHash: old[i].digest()}
		run := context.WithValue(ctx, approvedProposalKey{}, q)
		if err := e.captureEffectTarget(run, sql, map[string]any{}); !errors.Is(err, errTargetChanged) {
			t.Errorf("%s admitted replacement, error=%v", sql, err)
		}
	}
}
