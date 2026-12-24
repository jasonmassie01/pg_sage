package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Two physical databases deliberately reuse a plan ID and a receipt. Follow
// the public MCP arguments through the real production adapters and stores.
// Never start a listener, model, delivery service or execution loop here.
func handoffDatabase(t *testing.T, mgr *fleet.DatabaseManager, name string, id int,
	state, owner string) int64 {
	t.Helper()
	db := bootstrapped(t, "mcp_handoff_"+name)
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: name, DatabaseID: id, Pool: db,
		Status: &fleet.InstanceStatus{Connected: true}})
	var plan int64
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO sage.plan (goal, origin, origin_ref,
		database_id, status, plan_hash, created_by) VALUES ('PRIVATE_GOAL', 'agent', $1, $2,
		'halted', repeat('b',64), 'mcp:token:synthetic') RETURNING id`, owner, id).Scan(&plan))
	_, err := db.Exec(t.Context(), `INSERT INTO sage.plan_step
		(plan_id, ordinal, kind, metric, expected_direction, expected_source, deadline_minutes,
		on_improved, on_no_change, on_regressed, on_inconclusive, on_expired, state,
		action_log_id, verdict) VALUES ($1, 1, 'action', 'time_per_call', 'down', 'none', 5,
		'keep','keep','revert_step','halt_ask','halt_ask',$2,9007199254740993,'regressed')`,
		plan, state)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO sage.decision (database_id,
		feature, intent, verdict, risk_tier, reason, evidence_id, principal_id)
		VALUES ($1,$2,'optimize_query','parked','safe','PRIVATE_REASON','shared',$3)`,
		id, name, owner)
	require.NoError(t, err)
	return plan
}

func handoffPublicServer(t *testing.T, mgr *fleet.DatabaseManager) *mcp.Server {
	t.Helper()
	access := &fleetMCPAccess{manager: mgr}
	gate := &fleetStandingPolicyGate{manager: mgr}
	backend, err := mcp.NewProductionBackend(mcp.ProductionDependencies{
		Gate: gate, Planner: mcp.DeterministicIntentPlanner{},
		Executor: &fleetIntentExecutor{access: access, gate: gate},
		Policy:   access, Ledger: access, Value: access, Guarantees: access,
		Inbox:         api.InboxMCP(mgr, earned.NewRegistry(false)),
		WhyNot:        api.WhyNotMCP(mgr),
		RequestStatus: mcp.NewRequestStatusReader(fleetStatusPools(mgr)),
	})
	require.NoError(t, err)
	return mcp.NewServer(backend).WithDirectory(fleetMCPDirectory{manager: mgr})
}

func handoffRead(t *testing.T, s *mcp.Server, ctx context.Context, tool string,
	args any, refused bool) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}})
	require.NoError(t, err)
	var reply struct {
		Result struct {
			Structured map[string]any `json:"structuredContent"`
			IsError    bool           `json:"isError"`
		} `json:"result"`
	}
	raw := s.Handle(ctx, body)
	require.NoError(t, json.Unmarshal(raw, &reply))
	require.NotContains(t, string(raw), "PRIVATE_")
	require.Equal(t, refused, reply.Result.IsError, tool)
	require.NotNil(t, reply.Result.Structured)
	return reply.Result.Structured
}

func TestMCPHandoffPublicToolsFollowRecovery(t *testing.T) {
	agent := mcp.Principal{Actor: "token:synthetic", Kind: mcp.KindAgent,
		PrincipalID: "agp_abcdefghijklmnopqrst", Scopes: []mcp.Scope{mcp.ScopeRead},
		Databases: []string{"orders"}}
	mgr := fleet.NewManager(config.DefaultConfig())
	plan := handoffDatabase(t, mgr, "orders", 41, "failed", agent.PrincipalID)
	other := handoffDatabase(t, mgr, "billing", 42, "reverted", agent.PrincipalID)
	require.Equal(t, plan, other)
	ctx := mcp.WithPrincipal(t.Context(), agent)
	s := handoffPublicServer(t, mgr)
	args := map[string]any{"database": "orders", "handle": fmt.Sprintf("plan:%d", plan)}
	status := handoffRead(t, s, ctx, "get_request_status", args, false)
	require.Equal(t, "orders", status["database"])
	require.Equal(t, "halted", status["state"])
	next := status["next"].(map[string]any)
	require.Equal(t, "get_inbox", next["tool"])
	inbox := handoffRead(t, s, ctx, next["tool"].(string), next["arguments"], false)
	items := inbox["items"].([]any)
	require.Len(t, items, 1)
	item := items[0].(map[string]any)
	require.Equal(t, "orders", item["database"])
	require.Equal(t, fmt.Sprint(plan), item["id"])
	require.Equal(t, false, item["actionable"])
	require.Equal(t, status["recovery"], item["recovery"])
	require.Equal(t, "failed", item["recovery"].(map[string]any)["state"])
	require.Equal(t, "9007199254740993", item["recovery"].(map[string]any)["action_id"])
	why := handoffRead(t, s, ctx, "why_not", map[string]any{"database": "orders"}, false)
	require.Equal(t, "orders", why["database"])
	require.Len(t, why["links"].([]any), 10)
	checkHandoffLedger(t, s, ctx)
	for _, tool := range []string{"get_inbox", "get_ledger", "why_not", "get_request_status"} {
		got := handoffRead(t, s, ctx, tool, map[string]any{"database": "billing"}, true)
		require.Equal(t, "database_not_permitted", got["error"].(map[string]any)["reason"])
	}
}

func checkHandoffLedger(t *testing.T, s *mcp.Server, agent context.Context) {
	t.Helper()
	user := mcp.WithPrincipal(t.Context(), mcp.Principal{Actor: "user:193", Role: "operator"})
	for _, name := range []string{"orders", "billing"} {
		ctx := agent
		if name == "billing" {
			ctx = user
		}
		got := handoffRead(t, s, ctx, "get_ledger", map[string]any{"database": name,
			"filter": map[string]any{"evidence_id": "shared"}}, false)
		require.Equal(t, name, got["database"])
		entries := got["entries"].([]any)
		require.Len(t, entries, 1)
		require.Equal(t, "shared", entries[0].(map[string]any)["evidence_id"])
		require.Equal(t, name, entries[0].(map[string]any)["feature"])
		require.Equal(t, "parked", entries[0].(map[string]any)["decision"])
	}
}
