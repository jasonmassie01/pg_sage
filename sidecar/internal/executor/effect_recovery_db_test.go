package executor

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/verify"
)

func TestEffectVerifiedDropReceipt(t *testing.T) {
	e, id, rollback, name := revertFixture(t, "")
	ctx := t.Context()
	actions := executorIndexActions{exec: e}
	verdict := verify.Verdict{Revert: true, Status: "reverted", Reason: "test"}
	if err := actions.Revert(ctx, id, rollback, verdict); err != nil {
		t.Fatal(err)
	}
	if indexExists(t, e, name) {
		t.Fatal("verified drop had no effect")
	}
	var ok bool
	err := e.pool.QueryRow(ctx, `SELECT state='recorded' AND action_id=$1
   AND pre_state->'effect_target'->>'present'='true'
   AND pre_state->'effect_target'->>'object'=$2 AND operation=$3
   FROM sage.execution_attempt WHERE source_action_id=$1 AND effect_kind='recovery'`,
		id, name, rollback).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("verified recovery prior=%t err=%v", ok, err)
	}
}

func TestEffectReplaceUndoReceipt(t *testing.T) {
	f := newReplaceFixture(t, "b")
	id, err := f.run()
	if err != nil || id <= 0 {
		t.Fatalf("replacement id=%d err=%v", id, err)
	}
	if err := f.exec.RollbackAction(f.ctx, id, "manual undo"); err != nil {
		t.Fatal(err)
	}
	f.assertRolledBack(id)
	var ok bool
	err = f.pool.QueryRow(f.ctx, `SELECT state='recorded' AND action_id=$1
   AND pre_state->'effect_target'->>'present'='true'
   AND pre_state->'original_index'->>'present'='false'
   FROM sage.execution_attempt WHERE source_action_id=$1 AND effect_kind='recovery'`,
		id).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("replacement undo receipt=%t err=%v", ok, err)
	}
}

func TestEffectReplaceUndoPreservesConflictingOldName(t *testing.T) {
	f := newReplaceFixture(t, "b")
	id, err := f.run()
	if err != nil || id <= 0 {
		t.Fatalf("replacement id=%d err=%v", id, err)
	}
	f.must(t, "CREATE INDEX "+f.bare+"_a ON "+f.table+" (c)")
	err = f.exec.RollbackAction(f.ctx, id, "manual undo")
	if !errors.Is(err, ErrReplaceIdentityChanged) {
		t.Fatalf("conflicting old index name returned %v", err)
	}
	for _, name := range []string{f.oldIndex, f.newIndex} {
		if _, valid := f.index(name); !valid {
			t.Errorf("expected preserved index %s", name)
		}
	}
}

func TestEffectDescendantAddedAfterApproval(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.orders(a int,b int)")
	const sql = "ALTER TABLE public.orders ALTER COLUMN a SET STATISTICS 210"
	q := approveTableChange(t, e, "orders", sql, "")
	mustExec(t, pool, ctx, "CREATE TABLE public.other() INHERITS(public.orders)")
	run, err := e.RunApprovedAction(ctx, q, 1)
	if !errors.Is(err, errTargetChanged) || run.ActionLogID != 0 {
		t.Fatalf("new child outside approved target set: %+v %v", run, err)
	}
	if got := statTarget(t, ctx, pool, "public.other", "a"); got != nil && *got != -1 {
		t.Fatalf("new child target changed to %d", *got)
	}
}
