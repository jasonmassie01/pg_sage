package inbox

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The proposed SQL is deliberately stored as data. No statement from a plan
// may be executed or included in the Inbox by this read.
func inboxRiskPlan(t *testing.T, pool *pgxpool.Pool, state string) int64 {
	t.Helper()
	return scalarInt(t, pool, `INSERT INTO sage.plan (goal, origin, status, plan_hash, created_by)
		VALUES ('review', 'person', $1, repeat('a', 64), 'fixture')
		RETURNING id`, state)
}

func inboxRiskStep(t *testing.T, pool *pgxpool.Pool, plan int64, n int, state, action, sql string) {
	t.Helper()
	mustExec(t, pool, `INSERT INTO sage.plan_step
		(plan_id, ordinal, state, action_type, proposed_sql, kind, metric, expected_direction,
		 expected_source, deadline_minutes, on_improved, on_no_change, on_regressed,
		 on_inconclusive, on_expired)
		VALUES ($1,$2,$3,$4,$5,'action','time_per_call','down','none',60,
		 'keep','keep','revert_step','halt_ask','halt_ask')`, plan, n, state, action, sql)
}

func TestPlanInboxExecutionRisk(t *testing.T) {
	pool := inboxDB(t, "inbox_action_risk")
	svc, _ := inboxFleet(t, pool, "orders")
	req := Request{Databases: []string{"orders"}, Kinds: []Kind{KindPlanApproval}}
	const analyze = "ANALYZE public.orders"
	const index = "CREATE INDEX CONCURRENTLY i ON public.orders(id)"
	const high = "SELECT pg_terminate_backend(4242)"
	cases := []struct{ action, sql, want string }{
		{"analyze_table", analyze, RiskModerate},
		{"create_index_concurrently", index, RiskModerate},
		{"analyze_table", high, RiskHigh},
		{"terminate_backend", analyze, RiskHigh},
		{"unknown", analyze, RiskHigh},
		{"", "", RiskHigh},
	}
	for _, c := range cases {
		id := inboxRiskPlan(t, pool, "proposed")
		inboxRiskStep(t, pool, id, 1, "pending", "analyze_table", analyze)
		inboxRiskStep(t, pool, id, 2, "pending", c.action, c.sql)
		res := svc.List(t.Context(), req)
		if len(res.Items) != 1 || res.Items[0].Risk != c.want || res.LowerBound {
			t.Errorf("declaration %q, expected %s, got %+v", c.action, c.want, res)
		}
		raw, err := json.Marshal(res)
		if err != nil || strings.Contains(string(raw), "pg_terminate_backend") {
			t.Fatalf("Inbox exposed SQL: %s (%v)", raw, err)
		}
		mustExec(t, pool, "UPDATE sage.plan SET status = 'rejected' WHERE id = $1", id)
	}
}

func TestPlanInboxRiskIsSpecificToTheDecision(t *testing.T) {
	pool := inboxDB(t, "inbox_stage_risk")
	svc, _ := inboxFleet(t, pool, "orders")
	req := Request{Databases: []string{"orders"}, Kinds: []Kind{KindPlanApproval}}
	id := inboxRiskPlan(t, pool, "running")
	inboxRiskStep(t, pool, id, 1, "awaiting_approval", "analyze_table", "ANALYZE public.orders")
	inboxRiskStep(t, pool, id, 2, "awaiting_approval", "terminate_backend",
		"SELECT pg_terminate_backend(4242)")
	res := svc.List(t.Context(), req)
	if len(res.Items) != 2 || res.LowerBound {
		t.Fatalf("missing stages: %+v", res)
	}
	want := map[string]string{fmt.Sprintf("%d/1", id): RiskModerate,
		fmt.Sprintf("%d/2", id): RiskHigh}
	for _, item := range res.Items {
		if want[item.ID] != item.Risk {
			t.Errorf("stage %s risk %q, want %q", item.ID, item.Risk, want[item.ID])
		}
		delete(want, item.ID)
	}
	if len(want) != 0 {
		t.Fatalf("missing %v", want)
	}
}

func TestPlanInboxBoundsSQLPerDecision(t *testing.T) {
	pool := inboxDB(t, "inbox_stage_limit")
	svc, _ := inboxFleet(t, pool, "orders")
	req := Request{Databases: []string{"orders"}, Kinds: []Kind{KindPlanApproval}}
	const analyze = "ANALYZE public.orders"
	for _, tc := range []struct {
		bytes int
		want  string
	}{{16384, RiskModerate}, {16385, RiskHigh}} {
		id := inboxRiskPlan(t, pool, "proposed")
		for i, size := range []int{8192, tc.bytes - 8192} {
			sql := analyze + strings.Repeat(" ", size-len(analyze))
			inboxRiskStep(t, pool, id, i+1, "pending", "analyze_table", sql)
		}
		got := svc.List(t.Context(), req)
		if len(got.Items) != 1 || got.Items[0].Risk != tc.want || got.LowerBound {
			t.Errorf("for %d bytes want %s, got %+v", tc.bytes, tc.want, got)
		}
		mustExec(t, pool, "UPDATE sage.plan SET status = 'rejected' WHERE id = $1", id)
	}
}
