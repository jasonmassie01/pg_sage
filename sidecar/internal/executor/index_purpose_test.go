package executor

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/verify"
)

func realFKFinding(t *testing.T, table string) analyzer.Finding {
	t.Helper()
	snap := &collector.Snapshot{
		Tables: []collector.TableStats{{SchemaName: "public", RelName: table}},
		ForeignKeys: []collector.ForeignKey{{Schema: "public", TableName: table,
			Columns:        []string{"status"},
			ConstraintName: "line_order_fk", RefSchema: "public", ReferencedTable: "orders"}},
		Queries: []collector.QueryStats{
			{Query: "SELECT * FROM " + table + " WHERE id=$1", QueryID: 1},
			{Query: "SELECT count(*) FROM " + table, QueryID: 2},
			{Query: "UPDATE " + table + " SET id=$1", QueryID: 3},
		},
	}
	for _, r := range analyzer.AllRules {
		if r.Name == "missing_fk_indexes" {
			ff := r.Fn(snap, nil, nil, nil)
			if len(ff) != 1 {
				t.Fatalf("real rule returned %v", ff)
			}
			return ff[0]
		}
	}
	t.Fatal("missing rule")
	return analyzer.Finding{}
}

func TestIndexPurpose_OnlyFKCanHaveNoQueries(t *testing.T) {
	f := realFKFinding(t, "order_items")
	action, err := verifiedActionForFinding(f)
	if err != nil || action.Table != "public.order_items" ||
		action.Criterion.Purpose != "foreign_key" {
		t.Fatalf("fk action=%+v err=%v", action, err)
	}
	f.Category = "missing_index"
	if a, err := verifiedActionForFinding(f); err == nil || a.SQL != "" {
		t.Fatalf("unrelated action=%+v err=%v", a, err)
	}
}

func TestIndexPurpose_CatalogLeaseUsesActualTable(t *testing.T) {
	f := realFKFinding(t, "order_items")
	req := findingRequest(f, false)
	spec, ok := leaseSpecFor(ActionIntent{Request: req, Lease: &f})
	if !ok || len(spec.Targets) != 1 || spec.Targets[0] != `"public"."order_items"` {
		t.Fatalf("lease target for %q=%+v", f.RecommendedSQL, spec)
	}
}

func TestIndexPurpose_OnlyImprovementsAllowCreditAndCleanup(t *testing.T) {
	for _, outcome := range []string{"", verify.OutcomeNeutral, verify.OutcomeInsufficient,
		verify.OutcomeUnverifiable, verify.OutcomeRegressed} {
		t.Run("held_"+outcome, func(t *testing.T) {
			e, id, gate := retainedFixture(t, true, "")
			ctx := t.Context()
			if _, err := e.pool.Exec(ctx, `UPDATE sage.verification SET verdict='unverifiable'
				WHERE action_log_id=$1`, id); err != nil {
				t.Fatal(err)
			}
			v := verify.Verdict{Retain: true, Outcome: outcome, Status: "unverifiable"}
			if err := (&executorIndexActions{exec: e}).Retain(ctx, id, v); err != nil {
				t.Fatal(err)
			}
			var credited, verified bool
			err := e.pool.QueryRow(ctx, `SELECT a.toil_minutes_saved IS NOT NULL,v.verdict='success'
				FROM sage.action_log a JOIN sage.verification v ON a.verification_id=v.id
				WHERE a.id=$1`, id).Scan(&credited, &verified)
			if err != nil || credited || verified || gate.calls != 0 {
				t.Fatalf("credit=%v verified=%v cleanup=%d err=%v", credited, verified, gate.calls, err)
			}
			assertCleanupIndexes(t, e, false)
		})
	}
}

func TestIndexPurpose_ForeignKeyWatchWriteFailureReportsWithoutDropping(t *testing.T) {
	action := verifiedIndexAction{Criterion: verify.Criterion{Purpose: verify.PurposeForeignKey}}
	f := &fakeIndexVerifier{watchErr: verify.ErrStateNotPersisted}
	a := &fakeVerifiedIndexActions{}
	err := newVerifiedIndexLifecycle(f, a).WatchApplied(t.Context(), action, 111)
	if !errors.Is(err, verify.ErrStateNotPersisted) || a.retainCalls != 1 || a.revertCalls != 0 {
		t.Fatalf("err=%v retained=%d reverted=%d", err, a.retainCalls, a.revertCalls)
	}
}
