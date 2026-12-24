package api

import (
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
)

func recoveryFleet(t *testing.T) (*fleet.DatabaseManager, *earned.Registry) {
	t.Helper()
	mgr, reg := fleet.NewManager(config.DefaultConfig()), earned.NewRegistry(false)
	for _, fixture := range []struct{ db, state string }{
		{"billing", "reverted"}, {"orders", "failed"},
	} {
		pool := inboxInstance(t, mgr, reg, fixture.db)
		id := inboxExec(t, pool, `INSERT INTO sage.plan (goal, origin, status,
			plan_hash, created_by) VALUES ('PRIVATE_TEST_DETAIL', 'person',
			'halted', repeat('a', 64), 'alice') RETURNING id`)
		inboxExec(t, pool, `INSERT INTO sage.plan_step (plan_id, ordinal, kind, metric,
			expected_direction, expected_source, deadline_minutes, on_improved,
			on_no_change, on_regressed, on_inconclusive, on_expired, state,
			action_log_id, verdict) VALUES ($1, 1, 'action', 'time_per_call', 'down',
			'none', 5, 'keep', 'keep', 'revert_step', 'halt_ask', 'halt_ask',
			$2, 42, 'regressed') RETURNING id`, id, fixture.state)
		inboxExec(t, pool, `INSERT INTO sage.plan (goal, origin, status, plan_hash,
			created_by) VALUES ('ordinary', 'person', 'proposed', repeat('b', 64),
			'alice') RETURNING id`)
	}
	return mgr, reg
}

func TestRecoveryInboxAPIGrantScopeAndRisk(t *testing.T) {
	mgr, reg := recoveryFleet(t)
	h := inboxMux(mgr, reg, nil)
	const path = "/api/v1/inbox?kinds=plan_approval"
	first := readInbox(t, h, path+"&limit=1", testAdminUser())
	if first.Total != 4 || first.LowerBound || len(first.Items) != 1 ||
		first.Items[0]["database"] != "orders" || first.Items[0]["actionable"] != false {
		t.Error("a failed reversal must precede an older, successful reversal across databases")
	}
	for _, user := range []*auth.User{testViewerUser(), testOperatorUser(), testAdminUser()} {
		data := readInbox(t, h, path, user)
		if data.Total != 4 || len(data.Items) != 4 || data.LowerBound {
			t.Fatalf("%s saw %d plans", user.Role, data.Total)
		}
		for _, row := range data.Items {
			r, ok := row["recovery"].(map[string]any)
			if row["title"] == "ordinary" {
				if ok || row["actionable"] != (user.Role != auth.RoleViewer) {
					t.Errorf("ordinary approval changed for %s", user.Role)
				}
				continue
			}
			db := row["database"].(string)
			want := map[string]string{"orders": "failed", "billing": "reverted"}[db]
			if !ok || r["state"] != want || r["action_id"] != "42" ||
				row["actionable"] != false || row["title"] == "PRIVATE_TEST_DETAIL" {
				t.Errorf("%s saw a missing or actionable recovery for %s", user.Role, db)
			}
		}
	}
	src := &dbAuthzSource{}
	src.set(2, map[string]string{"billing": auth.RoleOperator})
	view := readInbox(t, inboxMux(mgr, reg, src), path+"&limit=1", dbOperator(2))
	if view.Total != 2 || view.LowerBound || len(view.Items) != 1 ||
		view.Items[0]["database"] != "billing" || view.Items[0]["actionable"] != false {
		t.Error("a hidden failed recovery leaked or affected a visible count")
	}
}

func TestRecoveryInboxMCPReadOnly(t *testing.T) {
	mgr, reg := recoveryFleet(t)
	server := mcp.NewServer(inboxOnlyBackend{InboxMCP(mgr, reg)})
	ctx := mcp.WithPrincipal(t.Context(), mcp.Principal{Actor: "user:3",
		Role: auth.RoleViewer, Databases: []string{"orders"}})
	raw := server.Handle(ctx, json.RawMessage(`{"jsonrpc":"2.0","id":1,`+
		`"method":"tools/call","params":{"name":"get_inbox",`+
		`"arguments":{"kinds":["plan_approval"],"limit":1}}}`))
	var rpc struct {
		Result struct {
			Structured inboxResult `json:"structuredContent"`
			IsError    bool        `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &rpc); err != nil || rpc.Result.IsError {
		t.Fatalf("get_inbox RPC error=%t, decode=%v", rpc.Result.IsError, err)
	}
	result := rpc.Result.Structured
	if result.Total != 2 || len(result.Items) != 1 || result.LowerBound {
		t.Fatalf("expected one limited item within two scoped plans, got %d", result.Total)
	}
	row := result.Items[0]
	r, ok := row["recovery"].(map[string]any)
	if !ok || r["state"] != "failed" || row["database"] != "orders" ||
		row["actionable"] != false || r["action_id"] != "42" {
		t.Error("MCP failed to preserve the scoped, read-only recovery")
	}
}
