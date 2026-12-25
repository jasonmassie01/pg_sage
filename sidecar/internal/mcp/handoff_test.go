package mcp

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// The same request is readable from structuredContent and the JSON text block.
// Exercise HTTP and the product reader. Only the event fanout is simulated.
func handoffHTTP(t *testing.T, url, tool, args string) map[string]any {
	t.Helper()
	resp, body := post(t, url, toolCall(tool, args), nil)
	require.Equal(t, 200, resp.StatusCode)
	result := objectMap(t, body["result"])
	require.True(t, result["isError"] != true, "failed %s", tool)
	content := objectMap(t, result["structuredContent"])
	blocks := result["content"].([]any)
	require.Len(t, blocks, 1)
	require.JSONEq(t, mustJSON(t, content),
		fencedPayload(t, tool, objectMap(t, blocks[0])["text"].(string)))
	return content
}

func handoffHalt(t *testing.T, pool *pgxpool.Pool, p Principal) int64 {
	t.Helper()
	var plan int64
	require.NoError(t, pool.QueryRow(t.Context(), `INSERT INTO sage.plan
		(goal, origin, origin_ref, status, plan_hash, created_by)
		VALUES ('PRIVATE_GOAL', 'agent', $1, 'halted', repeat('a',64), $2) RETURNING id`,
		p.PrincipalID, "mcp:"+p.Actor).Scan(&plan))
	_, err := pool.Exec(t.Context(), `INSERT INTO sage.plan_step (plan_id, ordinal, kind,
		metric, expected_direction, expected_source, deadline_minutes, on_improved,
		on_no_change, on_regressed, on_inconclusive, on_expired, state,
		action_log_id, verdict, state_reason) VALUES
		($1, 1, 'action', 'time_per_call', 'down', 'none', 5, 'keep', 'keep',
		'revert_step', 'halt_ask', 'halt_ask', 'reverted', 2, 'regressed', ''),
		($1, 2, 'action', 'time_per_call', 'down', 'none', 5, 'keep', 'keep',
		'revert_step', 'halt_ask', 'halt_ask', 'failed', 9007199254740993, 'improved',
		'PRIVATE_STEP_DETAIL')`, plan)
	require.NoError(t, err)
	return plan
}

func TestHandoffHaltedPlanNeedsInspection(t *testing.T) {
	pool, hub, urlFor := statusDB(t)
	agent := agentPrincipalOf("handoff")
	id := handoffHalt(t, pool, agent)
	handle := fmt.Sprintf("plan:%d", id)
	for _, tool := range []string{toolGetRequestStatus, toolWaitForDecision} {
		args := map[string]any{"database": "orders", "handle": handle}
		if tool == toolWaitForDecision {
			args["timeout_seconds"] = 1
		}
		got := handoffHTTP(t, urlFor(agent), tool, mustJSON(t, args))
		verifyHandoffRecovery(t, got, handle)
		_, denied := httpTool(t, urlFor(agentPrincipalOf("other")), tool, mustJSON(t, args))
		require.Equal(t, "not_found", denied["reason"])
		require.NotContains(t, mustJSON(t, denied), "9007199254740993")
	}
	require.Zero(t, hub.count(), "finish every subscription")
	var state string
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT status FROM sage.plan
		WHERE id=$1`, id).Scan(&state))
	require.Equal(t, "halted", state)
}

func verifyHandoffRecovery(t *testing.T, got map[string]any, handle string) {
	t.Helper()
	require.Equal(t, handle, got["handle"])
	require.Equal(t, "orders", got["database"])
	require.Equal(t, "halted", got["state"])
	require.NotContains(t, mustJSON(t, got), "PRIVATE_")
	require.Contains(t, got["outcome"].(string), "Rollback unconfirmed")
	require.Contains(t, got["outcome"].(string), "live database state")
	r := objectMap(t, got["recovery"])
	require.Equal(t, "failed", r["state"])
	require.Equal(t, float64(2), r["step"])
	require.Equal(t, "improved", r["verdict"])
	require.Equal(t, "9007199254740993", r["action_id"])
	next := objectMap(t, got["next"])
	require.Equal(t, toolGetInbox, next["tool"])
	require.Equal(t, map[string]any{"database": "orders", "kinds": []any{"plan_approval"}},
		next["arguments"])
	require.Equal(t, "#/actions?tab=plans&plan="+strings.TrimPrefix(handle, "plan:")+
		"&database=orders", got["href"])
}

func TestHandoffRequesterCannotBeReplacedByHandleOrActor(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	owner := agentPrincipalOf("original")
	id := handoffHalt(t, pool, owner)
	other := agentPrincipalOf("reassigned")
	other.Actor = owner.Actor
	args := fmt.Sprintf(`{"database":"orders","handle":"plan:%d"}`, id)
	_, failure := httpTool(t, urlFor(other), toolGetRequestStatus, args)
	if failure == nil || failure["reason"] != "not_found" {
		t.Fatal("a mismatched principal saw another requester's plan by sharing an actor")
	}
}

// The proposing call is simulated. Its linked decisions are read from PostgreSQL.
type handoffLedger struct {
	recordingBackend
	store *PostgresAccess
}

func (l *handoffLedger) GetLedger(ctx context.Context, q LedgerRequest) (LedgerResult, error) {
	return l.store.GetLedger(ctx, q)
}

func handoffDecisions(t *testing.T) (*Server, string) {
	t.Helper()
	access, pool := newPostgresIntentAccess(t)
	var receipt string
	require.NoError(t, pool.QueryRow(t.Context(), `INSERT INTO sage.decision
		(database_id, feature, intent, verdict, risk_tier, reason, evidence_id, created_at)
		VALUES (1, 'handoff', 'optimize_query', 'parked', 'safe', 'PRIVATE_REASON',
		gen_random_uuid()::text, now() - interval '1 hour') RETURNING evidence_id`).Scan(&receipt))
	_, err := pool.Exec(t.Context(), `INSERT INTO sage.decision (database_id, feature, intent,
		verdict, risk_tier, reason, evidence_id)
		SELECT 1, 'handoff', 'optimize_query', 'execute', 'safe', 'PRIVATE_REASON',
		gen_random_uuid()::text FROM generate_series(1,101)`)
	require.NoError(t, err)
	backend := &handoffLedger{store: access}
	backend.changeResult = ChangeResult{Decision: "parked", EvidenceID: receipt}
	return NewServer(backend).WithDirectory(fleetOf("orders", "billing")), receipt
}

func TestHandoffBusyLedgerFollowsOriginalReceipt(t *testing.T) {
	server, receipt := handoffDecisions(t)
	user := Principal{Actor: "user:test", Role: "operator"}
	url := httpServer(t, server, &user).URL
	change := handoffHTTP(t, url, "request_change",
		`{"database":"orders","intent":{"kind":"optimize_query","query_id":7}}`)
	require.Equal(t, "change:"+receipt, change["handle"])
	poll := objectMap(t, change["status"])
	require.Equal(t, "get_ledger", poll["tool"])
	got := handoffHTTP(t, url, poll["tool"].(string), mustJSON(t, poll["arguments"]))
	entries := got["entries"].([]any)
	if len(entries) != 1 || objectMap(t, entries[0])["evidence_id"] != receipt {
		t.Fatalf("returned status instructions lost the held decision among %d entries", len(entries))
	}
	require.Equal(t, "orders", got["database"])
	require.Equal(t, false, got["truncated"])
	require.Equal(t, "parked", objectMap(t, entries[0])["decision"])
	require.NotContains(t, mustJSON(t, got), "PRIVATE_")
}

func TestHandoffLedgerMissingEvidenceIsNotLatest(t *testing.T) {
	server, _ := handoffDecisions(t)
	ctx := restricted("orders")
	got := mustSucceed(t, callTool(server, ctx, "get_ledger",
		`{"database":"orders","filter":{"evidence_id":"unknown-request"}}`))
	if n := len(got["entries"].([]any)); n != 0 {
		t.Fatalf("missing evidence was silently replaced with %d unrelated decisions", n)
	}
	require.Equal(t, "orders", got["database"])
	require.Equal(t, false, got["truncated"])
	page := mustSucceed(t, callTool(server, ctx, "get_ledger",
		`{"database":"orders","filter":{"feature":"handoff","limit":1}}`))
	require.Len(t, page["entries"].([]any), 1)
	require.Equal(t, true, page["truncated"])
	require.Equal(t, "orders", page["database"])
	mustFail(t, callTool(server, ctx, "get_ledger", `{"database":"billing"}`),
		"database_not_permitted")
}
