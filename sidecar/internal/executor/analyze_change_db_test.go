package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/verify"
)

func TestAnalyzeProofCancelledReadAndRestrictedCounters(t *testing.T) {
	j := newAnalyzeJob(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a, err := j.exec.admitAnalyze(ctx, j.sql, j.obj, nil, ActionPolicyDecision{})
	if a != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrActionWithheld) {
		t.Fatalf("cancelled catalog read lost its cause, got=%v err=%v", a, err)
	}
	cfg := j.pool.Config()
	cfg.ConnConfig.RuntimeParams["track_counts"] = "off"
	acting, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(acting.Close)
	j.exec.WithActionPool(acting)
	id, err := j.manual(t.Context())
	if id != 0 || !errors.Is(err, ErrActionWithheld) ||
		!strings.Contains(err.Error(), "track_counts") {
		t.Fatalf("unobservable refresh returned %d %v", id, err)
	}
	j.untouched(t)
}

func TestAnalyzeProofFreshRoleCheckUnderTransaction(t *testing.T) {
	j := newAnalyzeJob(t)
	ctx := t.Context()
	acting, role := grantsRoleNamed(t, testdb.SkipUnlessLive(t), vpRoleName("anrevoked"))
	mustExec(t, j.pool, ctx, "ALTER TABLE "+j.obj+" OWNER TO "+pgx.Identifier{role}.Sanitize())
	j.exec.WithActionPool(acting)
	admission, err := j.exec.admitAnalyze(ctx, j.sql, j.obj, nil, ActionPolicyDecision{})
	if err != nil || admission == nil || admission.Relation == 0 {
		t.Fatalf("owner was not admitted, got=%v err=%v", admission, err)
	}
	before := map[string]any{"analyze_admission": *admission}
	if err := j.exec.captureEffectTarget(ctx, j.sql, before); err != nil {
		t.Fatal(err)
	}
	mustExec(t, j.pool, ctx, "ALTER TABLE "+j.obj+" OWNER TO CURRENT_USER")
	err = j.exec.executeAnalyze(ctx, j.sql, before, ActionPolicyDecision{})
	if !errors.Is(err, ErrMaintenancePrivilegeMissing) || checkAnalyzeCooldown(
		j.exec.analyzeKey(*admission), 30) {
		t.Fatalf("stale owner retained rights or cooldown, got %v", err)
	}
	j.untouched(t)
}

func TestAnalyzeProofSeparateDatabaseOwner(t *testing.T) {
	p := concDB(t)
	ctx := t.Context()
	mustExec(t, p, ctx, `CREATE TABLE public.analyze_scope_orders (a int,b int)`)
	j := scopedAnalyzeJob(t, p, "owner_approval")
	j.load(t, 10001)
	acting, role := grantsRoleNamed(t, p.Config().ConnString(), vpRoleName("andbowner"))
	db := pgx.Identifier{p.Config().ConnConfig.Database}.Sanitize()
	mustExec(t, p, ctx, "ALTER DATABASE "+db+" OWNER TO "+pgx.Identifier{role}.Sanitize())
	t.Cleanup(func() {
		mustExec(t, p, context.Background(), "ALTER DATABASE "+db+" OWNER TO CURRENT_USER")
	})
	j.exec.WithActionPool(acting)
	id, err := j.manual(ctx)
	if id <= 0 || err != nil {
		t.Fatalf("database owner blocked, id=%d err=%v", id, err)
	}
	requireAnalyzeProof(t, p, id, j.obj)
}

func TestAnalyzeProofDifferentActionDatabase(t *testing.T) {
	ctx := t.Context()
	p, other := concDB(t), concDB(t)
	for _, pool := range []*pgxpool.Pool{p, other} {
		mustExec(t, pool, ctx, `CREATE TABLE public.analyze_scope_orders (a int,b int)`)
	}
	j := scopedAnalyzeJob(t, p, "split")
	j.exec.WithActionPool(other)
	id, err := j.manual(ctx)
	if id != 0 || !errors.Is(err, errTargetChanged) {
		t.Fatalf("another database admitted, id=%d err=%v", id, err)
	}
	var untouched bool
	err = other.QueryRow(ctx, `SELECT last_analyze IS NULL AND analyze_count=0
		FROM pg_stat_user_tables WHERE relid=to_regclass($1)`, j.obj).Scan(&untouched)
	if err != nil || !untouched {
		t.Fatalf("other table touched, unchanged=%v err=%v", untouched, err)
	}
}

func TestAnalyzeProofCooldownBindsPhysicalTable(t *testing.T) {
	p := concDB(t)
	ctx := t.Context()
	for i := 0; i < 2; i++ {
		mustExec(t, p, ctx, `DROP TABLE IF EXISTS public.analyze_scope_orders;
			CREATE TABLE public.analyze_scope_orders(a int,b int)`)
		j := scopedAnalyzeJob(t, p, "same_member")
		j.load(t, 10001)
		id, err := j.manual(ctx)
		if id <= 0 || err != nil {
			t.Fatalf("fresh table %d held, id=%d err=%v", i, id, err)
		}
		requireAnalyzeProof(t, p, id, j.obj)
	}
}

func TestAnalyzeProofCountersCannotMigrateToAnotherAction(t *testing.T) {
	j := newAnalyzeJob(t)
	ctx := t.Context()
	before := map[string]any{}
	j.exec.predictAction(ctx, j.sql, nil, before)
	if err := j.exec.captureEffectTarget(ctx, j.sql, before); err != nil {
		t.Fatal(err)
	}
	target, ok := before["effect_target"].(effectTarget)
	proof := freshAnalyzeExecution()
	if !ok || !target.Present || target.TableOID == proof.Before.Relation {
		t.Fatal("fixture needs a distinct physical target")
	}
	before["analyze_execution"] = proof
	data, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	id := insertVerifiedAction(t, j.pool, verifiedActionRow{
		sql: j.sql, before: string(data), executedAt: time.Now().UTC(),
	})
	j.exec.verifyImmediate(ctx, id)
	got := storedOutcome(t, j.pool, id)
	if got.Verdict != verify.OutcomeUnverifiable || !strings.Contains(got.Reason, "ANALYZE") {
		t.Fatalf("another table's counters earned %q", got.Verdict)
	}
}
