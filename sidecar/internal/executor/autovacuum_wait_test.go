package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/policy"
)

// Exercise both authorization points and the real server factor, on an
// exclusive disposable cluster so other packages cannot see the reload.
func TestIncidentHoldReloadDuringFinalApproval(t *testing.T) {
	pool, ctx := exclusiveDB(t, "change the global autovacuum factor during approval")
	e := configTestExecutor(pool)
	table := reloptionTable(t, ctx, pool, "av_approval", "")
	if _, err := pool.Exec(ctx, `INSERT INTO public.av_approval
		SELECT i, 'v' FROM generate_series(1,1000) g(i); ANALYZE public.av_approval`); err != nil {
		t.Fatal(err)
	}
	decision := vpDecision(t, ctx, pool, table)
	attempts := 0
	executed := false
	sql := "ALTER TABLE public.av_approval SET (autovacuum_vacuum_scale_factor = 0.05)"
	_, err := e.Apply(ctx, ActionIntent{
		SlotHeld: true, Request: policy.ActionRequest{SQL: sql, Feature: "vacuum"},
		Authorize: func(ctx context.Context) (ActionPolicyDecision, error) {
			attempts++
			if attempts == 2 {
				lowerServerFactor(t, ctx, pool)
			}
			return ActionPolicyDecision{Decision: PolicyDecisionExecute,
				DecisionID: decision, RiskTier: "safe"}, nil
		},
		Execute: func(ctx context.Context, _ ActionPolicyDecision) (int64, error) {
			executed = true
			_, err := pool.Exec(ctx, sql)
			return 0, err
		},
	})
	var w *WithheldError
	if attempts != 2 || executed || !errors.As(err, &w) ||
		w.Decision.BlockedReason != "changed_meanwhile" {
		t.Fatalf("%d approvals, execution=%v, refusal=%v", attempts, executed, err)
	}
	if got := reloptions(t, ctx, pool, table); len(got) != 0 {
		t.Errorf("refused approval changed the table: %v", got)
	}
	verdict, reason, detail := vpDecisionRow(t, ctx, pool, decision)
	if verdict != "blocked" || reason != "changed_meanwhile" || !strings.Contains(detail, "later") {
		t.Errorf("missing reason: %s %s %q", verdict, reason, detail)
	}
}

func lowerServerFactor(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	t.Cleanup(func() {
		for _, stmt := range []string{
			"ALTER SYSTEM RESET autovacuum_vacuum_scale_factor",
			"SELECT pg_reload_conf()",
		} {
			if _, err := pool.Exec(context.Background(), stmt); err != nil {
				t.Errorf("restore server factor: %v", err)
			}
		}
	})
	for _, stmt := range []string{
		"ALTER SYSTEM SET autovacuum_vacuum_scale_factor=0.01",
		"SELECT pg_reload_conf()",
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		var value string
		if err := pool.QueryRow(ctx, "SHOW autovacuum_vacuum_scale_factor").Scan(&value); err != nil {
			t.Fatal(err)
		}
		if value == "0.01" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("reload did not take effect")
}

func TestIncidentHoldTriggerBoundaries(t *testing.T) {
	for _, tc := range []struct {
		base, factor string
		insert       bool
	}{
		{"", "0.5", false}, {"-1", "0.01", false}, {"-2", "0", true}, {"1", "-1", true},
		{"1", "NaN", true}, {"1", "Inf", false}, {"1", "", true},
	} {
		if n, err := vacuumTrigger(tc.base, tc.factor, 12, tc.insert); err == nil || n != 0 {
			t.Errorf("accepted invalid trigger %+v: %v, %v", tc, n, err)
		}
	}
	before := map[string]string{deadBase: "100", deadFactor: "0.1", insBase: "-1", insFactor: "0.1"}
	for _, changes := range []map[string]string{
		{deadBase: "150", deadFactor: "0.05"}, {insBase: "10"}, {insFactor: "0.05"}, nil,
	} {
		if later, err := delayedVacuum(1000, before, changes); err != nil || later != "" {
			t.Errorf("refused equivalent or earlier trigger %v: %s, %v", changes, later, err)
		}
	}
}

func TestIncidentHoldCompactSet(t *testing.T) {
	sql := "ALTER TABLE public.av_approval SET(autovacuum_vacuum_scale_factor=0.05)"
	if got := maintenanceActionType(sql); got != "set_table_autovacuum" {
		t.Fatalf("compact SET skipped admission: %q", got)
	}
}
