package executor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"

	"github.com/pg-sage/sidecar/internal/policy"
)

const createStatus = "CREATE INDEX CONCURRENTLY first ON public.orders (status)"

func TestPriorBuild_UsesShapeAndLiveIdentity(t *testing.T) {
	f := newIndexDropFixture(t)
	ctx := t.Context()
	const otherName = "CREATE INDEX CONCURRENTLY second ON public.orders USING btree (status)"
	check := func(sql, how string) {
		t.Helper()
		got, err := f.e.priorBuild(ctx, sql)
		if err != nil || (how == "" && got != nil) ||
			(how != "" && (got == nil || got.How != how || got.ActionID <= 0 || got.EndedAt.IsZero())) {
			t.Fatalf("priorBuild(%q)=%+v %v, want %q", sql, got, err, how)
		}
	}
	mustExec(t, f.pool, ctx, createStatus)
	if _, err := f.pool.Exec(ctx, `INSERT INTO sage.action_log
    (action_type,sql_executed,outcome,before_state)
    VALUES ('create_index',$1,'success',jsonb_build_object(
      'created_index_oid','public.first'::regclass::oid::bigint))`, createStatus); err != nil {
		t.Fatal(err)
	}
	check(otherName, "")
	mustExec(t, f.pool, ctx, "DROP INDEX public.first")
	check(otherName, "removed_outside")
	check("CREATE INDEX second ON public.orders (id)", "")
	mustExec(t, f.pool, ctx, `INSERT INTO sage.action_log (action_type,sql_executed,outcome)
    VALUES ('drop_index','DROP INDEX CONCURRENTLY public.first','success')`)
	check(otherName, "")
	mustExec(t, f.pool, ctx, `UPDATE sage.action_log SET outcome='failed'`)
	check(otherName, "")
	mustExec(t, f.pool, ctx, `UPDATE sage.action_log SET outcome='rolled_back',
    executed_at=now()-interval '364 days' WHERE action_type='create_index'`)
	check(otherName, "undone_by_person")
	mustExec(t, f.pool, ctx, `UPDATE sage.action_log SET executed_at=now()-interval '366 days'`)
	check(otherName, "")
}

func TestPriorBuild_ApplyNeedsAnotherYes(t *testing.T) {
	f := newIndexDropFixture(t)
	ctx := t.Context()
	var runs int
	for n := 0; n < 6; n++ {
		sql := fmt.Sprintf("CREATE INDEX CONCURRENTLY status_%d ON public.orders (status)", n)
		intent := ActionIntent{Request: policy.ActionRequest{SQL: sql},
			Authorize: func(context.Context) (ActionPolicyDecision, error) {
				return ActionPolicyDecision{Decision: PolicyDecisionExecute}, nil
			},
			Execute: func(ctx context.Context, _ ActionPolicyDecision) (int64, error) {
				runs++
				if _, err := f.pool.Exec(ctx, sql); err != nil {
					return 0, err
				}
				if _, err := f.pool.Exec(ctx, "DROP INDEX public.status_0"); err != nil {
					return 0, err
				}
				var id int64
				err := f.pool.QueryRow(ctx, `INSERT INTO sage.action_log
             (action_type,sql_executed,outcome) VALUES ('create_index',$1,'rolled_back')
             RETURNING id`, sql).Scan(&id)
				return id, err
			}}
		id, err := f.e.Apply(ctx, intent)
		if n == 0 {
			if id <= 0 || err != nil {
				t.Fatalf("first = %d %v", id, err)
			}
			continue
		}
		var refused *WithheldError
		if !errors.As(err, &refused) || refused.Decision.Decision != PolicyDecisionQueueApproval ||
			!refused.Decision.RequiresApproval || id != 0 || runs != 1 {
			t.Fatalf("repeat=%d id=%d err=%v runs=%d", n, id, err, runs)
		}
	}
}

func TestPriorBuild_UnreadableHistory(t *testing.T) {
	f := newIndexDropFixture(t)
	mustExec(t, f.pool, t.Context(), "ALTER TABLE sage.action_log RENAME TO history_not_available")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			d := f.e.rebuildDecision(t.Context(), ActionIntent{
				Request: policy.ActionRequest{SQL: createStatus}}, ActionPolicyDecision{
				Decision: PolicyDecisionExecute})
			if d.Decision != PolicyDecisionQueueApproval || !d.RequiresApproval || d.Detail == "" {
				t.Errorf("history unavailable, decision=%+v", d)
			}
		})
	}
	wg.Wait()
}

func TestPriorBuild_AnotherColumnAndApproval(t *testing.T) {
	f := newIndexDropFixture(t)
	ctx := t.Context()
	if _, err := f.pool.Exec(ctx, `INSERT INTO sage.action_log
    (action_type,sql_executed,outcome) VALUES ('create_index',$1,'rolled_back')`,
		createStatus); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		sql      string
		approved bool
	}{
		{"CREATE INDEX CONCURRENTLY also_code ON public.orders (code)", false},
		{createStatus, true},
	} {
		intent := ActionIntent{Request: policy.ActionRequest{SQL: tt.sql},
			Authorize: func(context.Context) (ActionPolicyDecision, error) {
				return ActionPolicyDecision{Decision: PolicyDecisionExecute}, nil
			},
			Execute: func(ctx context.Context, _ ActionPolicyDecision) (int64, error) {
				_, err := f.pool.Exec(ctx, tt.sql)
				return 7, err
			}}
		if tt.approved {
			intent.TargetLease = operatorLease(tt.sql, nil)
		}
		if id, err := f.e.Apply(ctx, intent); err != nil || id != 7 {
			t.Fatalf("Apply(%q) = %d %v", tt.sql, id, err)
		}
	}
	var n int
	err := f.pool.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_indexes
 WHERE schemaname='public' AND indexname IN ('also_code', 'first')`).Scan(&n)
	if err != nil || n != 2 {
		t.Fatalf("index count=%d %v", n, err)
	}
}

func TestPriorBuild_UnreadableObserverWithoutActionRole(t *testing.T) {
	e := New(lazyPool(t, "observer"), config.DefaultConfig(), time.Time{}, nopLog)
	executed := 0
	id, err := e.Apply(t.Context(), executeIntent(&executed))
	var withheld *WithheldError
	if !errors.As(err, &withheld) || withheld.Decision.BlockedReason != indexHistoryUnavailable ||
		!rebuildApproval(withheld.Decision) || executed != 0 || id != 0 {
		t.Fatalf("Apply = %d, %v, executed=%d", id, err, executed)
	}
}

func TestPriorBuild_RealFKQuestionAfterExternalRemoval(t *testing.T) {
	fx := newLegacyFixture(t, "missing_fk_index", nil, ownRollback)
	// An earlier completed recommendation no longer appears in the candidate list.
	// Record that completed build, then offer the real analyzer finding anew.
	mustExec(t, fx.pool, fx.ctx, fx.f.RecommendedSQL)
	index := createIndexIdentifier(fx.f.RecommendedSQL)
	if _, err := fx.pool.Exec(fx.ctx, `INSERT INTO sage.action_log
		(action_type,sql_executed,outcome,before_state)
		VALUES ('create_index',$1,'success',jsonb_build_object(
			'created_index_oid',to_regclass($2)::oid::bigint))`,
		fx.f.RecommendedSQL, "public."+index); err != nil {
		t.Fatal(err)
	}
	if !fx.indexExists(t, index) {
		t.Fatalf("initial build missing: %s", index)
	}
	mustExec(t, fx.pool, fx.ctx, fx.f.RollbackSQL)
	for range 3 {
		fx.exec.RunCycle(fx.ctx, false)
	}
	if fx.indexExists(t, index) || fx.actions(t, fx.f.RecommendedSQL) != 1 {
		t.Fatal("externally removed index was silently rebuilt")
	}
	row := fx.onlyQueueRow(t)
	if row.Status != "pending" || row.ProposedSQL != fx.f.RecommendedSQL {
		t.Fatalf("want one pending build: %+v", row)
	}
}
