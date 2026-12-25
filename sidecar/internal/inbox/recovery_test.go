package inbox

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
)

const recoveryStep = `INSERT INTO sage.plan_step (plan_id, ordinal, kind, metric,
	expected_direction, expected_source, deadline_minutes, on_improved, on_no_change,
	on_regressed, on_inconclusive, on_expired, state, action_log_id, verdict, state_reason)
	VALUES ($1, $2, 'action', 'time_per_call', 'down', 'none', 60, 'keep', 'keep',
	'revert_step', 'halt_ask', 'halt_ask', $3, $4, $5, 'PRIVATE_TEST_DETAIL rollback failed')`

func haltedPlan(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	return scalarInt(t, pool, `INSERT INTO sage.plan (goal, origin, status, plan_hash, created_by)
		VALUES ('PRIVATE_TEST_DETAIL', 'person', 'halted', repeat('a', 64), 'alice')
		RETURNING id`)
}

type recoveryBody struct {
	State    string `json:"state"`
	Step     int    `json:"step"`
	ActionID string `json:"action_id"`
	Verdict  string `json:"verdict"`
}

func recoveryOf(t *testing.T, item Item) *recoveryBody {
	t.Helper()
	var dto struct {
		Recovery *recoveryBody `json:"recovery"`
	}
	data, err := json.Marshal(item)
	if err != nil {
		t.Error(err)
		return nil
	}
	if err := json.Unmarshal(data, &dto); err != nil {
		t.Error(err)
		return nil
	}
	return dto.Recovery
}

func TestRecoveryInboxBeforeLocalAndFleetLimits(t *testing.T) {
	pool := inboxDB(t, "recovery_limits")
	db := config.StandaloneAlias("orders & tax")
	svc, _ := inboxFleet(t, pool, db)
	mustExec(t, pool, `INSERT INTO sage.plan (goal, origin, status, plan_hash, created_by)
		SELECT 'previous', 'person', 'proposed', repeat('b', 64), 'alice'
		FROM generate_series(1,200)`)
	req := Request{Databases: []string{db}, Kinds: []Kind{KindPlanApproval}, Limit: 500}
	before := svc.List(t.Context(), req)
	if before.Total != 200 || before.Truncated || before.LowerBound || len(before.Errors) != 0 {
		t.Fatalf("exactly 200 should be complete, got %d errors=%v", before.Total, before.Errors)
	}
	pid := haltedPlan(t, pool)
	mustExec(t, pool, recoveryStep, pid, 3, "reverted", 12, "regressed")
	mustExec(t, pool, recoveryStep, pid, 2, "failed", int64(9223372036854775807), "improved")
	res := svc.List(t.Context(), req)
	if !res.Truncated || !res.LowerBound || res.Total != 200 || len(res.Items) != 200 ||
		res.CountsByKind[KindPlanApproval] != 200 {
		t.Fatalf("count=%d truncated=%v lower=%v errors=%v", res.Total, res.Truncated,
			res.LowerBound, res.Errors)
	}
	it := res.Items[0]
	wantHref := fmt.Sprintf("#/actions?tab=plans&plan=%d&database=%s", pid, db)
	if it.ID != fmt.Sprint(pid) || it.Actionable || it.Kind != KindPlanApproval ||
		it.Database != db || it.Href != wantHref || it.Risk != RiskHigh ||
		strings.Contains(it.Title+it.Why, "PRIVATE_TEST_DETAIL") ||
		!strings.Contains(strings.ToLower(it.Title+it.Why), "rollback") {
		t.Fatalf("expected read-only recovery item first, got %s on %s", it.ID, it.Database)
	}
	want := recoveryBody{"failed", 2, "9223372036854775807", "improved"}
	if rec := recoveryOf(t, it); rec == nil || *rec != want {
		t.Fatalf("checkpoint recovery=%+v want=%+v", rec, want)
	}
}

func TestRecoveryInboxHaltTransitions(t *testing.T) {
	pool := inboxDB(t, "recovery_transitions")
	const db = "ledger"
	svc, _ := inboxFleet(t, pool, db)
	req := Request{Databases: []string{db}, Kinds: []Kind{KindPlanApproval}}
	id := haltedPlan(t, pool)
	mustExec(t, pool, recoveryStep, id, 1, "failed", nil, nil)
	ordinary := svc.List(t.Context(), req)
	if ordinary.Total != 1 || recoveryOf(t, ordinary.Items[0]) != nil {
		t.Fatal("failure text must never turn an execution refusal into a recovery")
	}
	mustExec(t, pool, `UPDATE sage.plan_step SET verdict='expired' WHERE plan_id=$1`, id)
	r := svc.List(t.Context(), req)
	if r.Total != 1 {
		t.Fatalf("missing action receipt lost the halt: count=%d", r.Total)
	}
	got := recoveryOf(t, r.Items[0])
	if got == nil || got.ActionID != "" || got.State != "failed" || got.Step != 1 {
		t.Fatalf("missing action receipt needs a recovery, got %+v", got)
	}
	mustExec(t, pool, `UPDATE sage.plan_step SET state='reverted', verdict='regressed',
		action_log_id=20 WHERE plan_id=$1`, id)
	want := recoveryBody{"reverted", 1, "20", "regressed"}
	r = svc.List(t.Context(), req)
	if r.Total != 1 || r.Items[0].Actionable || r.Items[0].Risk != RiskHigh {
		t.Fatal("expected a read-only recovery check")
	}
	if got := recoveryOf(t, r.Items[0]); got == nil || *got != want {
		t.Fatalf("reverted recovery=%+v", got)
	}
	mustExec(t, pool, `UPDATE sage.plan_step SET resumed_at=now() WHERE plan_id=$1`, id)
	if res := svc.List(t.Context(), req); res.Total != 1 || recoveryOf(t, res.Items[0]) != nil {
		t.Fatal("an earlier reversal cannot explain a later unrelated halt")
	}
	mustExec(t, pool, `UPDATE sage.plan SET status='cancelled' WHERE id=$1`, id)
	if res := svc.List(t.Context(), req); res.Total != 0 || res.LowerBound {
		t.Fatal("cancelled plan remained in the Inbox")
	}
}

func TestRecoveryInboxConcurrentReaders(t *testing.T) {
	pool := inboxDB(t, "recovery_concurrent")
	const db = "reported"
	svc, _ := inboxFleet(t, pool, db)
	id := haltedPlan(t, pool)
	mustExec(t, pool, recoveryStep, id, 1, "failed", 31, "regressed")
	var wg sync.WaitGroup
	for _, dbs := range [][]string{{db}, {}, {db}, {}} {
		wg.Go(func() {
			req := Request{Databases: dbs, Kinds: []Kind{KindPlanApproval}}
			r := svc.List(t.Context(), req)
			if r.Total != len(dbs) || r.LowerBound || len(r.Items) != len(dbs) {
				t.Errorf("scope=%v total=%d errors=%v", dbs, r.Total, r.Errors)
			} else if len(dbs) != 0 && recoveryOf(t, r.Items[0]) == nil {
				t.Error("read-only listing did not preserve the recovery")
			}
		})
	}
	wg.Wait()
	if n := scalarInt(t, pool, `SELECT COUNT(*) FROM sage.plan_step
		WHERE plan_id=$1 AND state='failed' AND resumed_at IS NULL`, id); n != 1 {
		t.Fatalf("repeated listing changed the recovery: got %d records", n)
	}
}

// A left-over waiting step cannot be approved while the plan is halted.
// A previous, unrelated reversal must not be relabelled as today's recovery.
func TestRecoveryInboxHaltedPlanCannotAskForAnotherStep(t *testing.T) {
	pool := inboxDB(t, "recovery_waiting_step")
	const db = "orders"
	svc, _ := inboxFleet(t, pool, db)
	req := Request{Databases: []string{db}, Kinds: []Kind{KindPlanApproval}}
	id := haltedPlan(t, pool)
	mustExec(t, pool, recoveryStep, id, 1, "reverted", 12, "no_change")
	mustExec(t, pool, recoveryStep, id, 2, "failed", 31, "regressed")
	mustExec(t, pool, recoveryStep, id, 3, "awaiting_approval", nil, nil)
	r := svc.List(t.Context(), req)
	if r.Total != 1 || r.LowerBound || len(r.Items) != 1 {
		t.Fatalf("expected only the halted plan, total=%d", r.Total)
	}
	if got := recoveryOf(t, r.Items[0]); got == nil || got.Step != 2 || r.Items[0].Actionable {
		t.Fatal("missing or actionable failed recovery")
	}
	mustExec(t, pool, `UPDATE sage.plan_step SET resumed_at=now()
		WHERE plan_id=$1 AND ordinal=2`, id)
	if res := svc.List(t.Context(), req); res.Total != 1 || recoveryOf(t, res.Items[0]) != nil {
		t.Fatal("earlier neutral rollback does not explain a later halt")
	}
}
