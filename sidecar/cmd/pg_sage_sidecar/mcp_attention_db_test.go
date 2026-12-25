package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Each physical database reuses the same receipts. An inaccessible source
// must never change either the count or the errors of a permitted one.
func attentionFixture(t *testing.T, mgr *fleet.DatabaseManager, name string, id int) *pgxpool.Pool {
	t.Helper()
	p := bootstrapped(t, "mcp_attention_"+name)
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: name, DatabaseID: id, Pool: p,
		Status: &fleet.InstanceStatus{Connected: true}})
	_, err := p.Exec(t.Context(), `INSERT INTO sage.execution_attempt
		(id,database_name,effect_kind,state,finding_id,recommendation_id,content_hash,
		 idempotency_key,operation,inverse,pre_state,started_at)
		OVERRIDING SYSTEM VALUE VALUES (9223372036854775807,$1,'finding',
		'executed_but_unrecorded',9007199254740993,9007199254740994,'PRIVATE_HASH',
		'PRIVATE_KEY','PRIVATE_OP','PRIVATE_INV','{"secret":"PRIVATE_DATA"}',
		now()-interval '6 hours')`, name)
	require.NoError(t, err)
	_, err = p.Exec(t.Context(), `INSERT INTO sage.review_run
		(id, database_name, kind, rubric_version, status, finished_at)
		VALUES (9007199254740999,$1,'review','v1','done',now())`, name)
	require.NoError(t, err)
	_, err = p.Exec(t.Context(), `INSERT INTO sage.review_investigation
		(run_id,database_name,profile,model,prompt,state,owner,lease_until,deadline,
		 remaining_calls,remaining_tokens,physical_database,database_oid,reviewer_oid,
		 history_id,reason,report)
		SELECT 9007199254740999,$1,'review_telemetry_v1','model','PRIVATE_PROMPT',
		 'waiting_operator','PRIVATE_OWNER',now(),now()+interval '2 hours',1,1,
		 current_database(),d.oid,r.oid,0,'PRIVATE_REASON','{"secret":"PRIVATE_REPORT"}'
		FROM pg_database d,pg_roles r WHERE d.datname=current_database() AND r.rolname=current_user`,
		name)
	require.NoError(t, err)
	return p
}

func attentionReadAgent(t *testing.T, allowed []string) context.Context {
	t.Helper()
	return mcp.WithPrincipal(t.Context(), mcp.Principal{Actor: "token:synthetic",
		Kind: mcp.KindAgent, PrincipalID: "agp_abcdefghijklmnopqrst",
		Scopes: []mcp.Scope{mcp.ScopeRead}, Databases: allowed})
}

func TestMCPHandoffAttentionPublicOptIn(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	p := attentionFixture(t, mgr, "orders", 41)
	s := handoffPublicServer(t, mgr)
	ctx := attentionReadAgent(t, []string{"orders"})
	args := map[string]any{"database": "orders", "kinds": []string{"advice"}}
	got := handoffRead(t, s, ctx, "get_inbox", args, false)
	require.Equal(t, float64(0), got["total"])
	args["attention"] = true
	got = handoffRead(t, s, ctx, "get_inbox", args, false)
	checkAttentionPair(t, got, "orders")
	args["limit"] = 1
	page := handoffRead(t, s, ctx, "get_inbox", args, false)
	require.Equal(t, float64(2), page["total"])
	require.Equal(t, false, page["lower_bound"])
	require.Equal(t, true, page["truncated"])
	require.Len(t, page["items"].([]any), 1)
	args["kinds"] = []string{"change_approval"}
	require.Equal(t, float64(0), handoffRead(t, s, ctx, "get_inbox", args, false)["total"])
	args["kinds"], args["attention"] = []string{"advice"}, false
	require.Equal(t, float64(0), handoffRead(t, s, ctx, "get_inbox", args, false)["total"])
	assertAttentionUntouched(t, p)
}

func checkAttentionPair(t *testing.T, got map[string]any, db string) {
	t.Helper()
	require.Equal(t, false, got["lower_bound"])
	require.Len(t, got["errors"].([]any), 0)
	require.Equal(t, float64(2), got["total"])
	require.Equal(t, float64(2), got["counts_by_kind"].(map[string]any)["advice"])
	items := got["items"].([]any)
	require.Len(t, items, 2)
	for _, raw := range items {
		item := raw.(map[string]any)
		require.Equal(t, db, item["database"])
		require.Equal(t, "advice", item["kind"])
		require.Equal(t, false, item["actionable"])
		require.Nil(t, item["handle"])
		require.Nil(t, item["agent"])
	}
	first, second := items[0].(map[string]any), items[1].(map[string]any)
	exec := first["attention"].(map[string]any)
	require.Equal(t, "execution_uncertain", exec["category"])
	require.Equal(t, "executed_but_unrecorded", exec["state"])
	require.Equal(t, "unknown", exec["change"])
	require.Equal(t, "operator", exec["owner"])
	require.Equal(t, "9223372036854775807", exec["attempt_id"])
	require.Equal(t, "9007199254740993", exec["finding_id"])
	require.Equal(t, "#/actions?tab=executed&database="+db, first["href"])
	review := second["attention"].(map[string]any)
	require.Equal(t, "review_paused", review["category"])
	require.Equal(t, "admin", review["owner"])
	require.Equal(t, "9007199254740999", review["run_id"])
	require.Equal(t, "#/review?db="+db+"&run=9007199254740999", second["href"])
}

func assertAttentionUntouched(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	var attempts, waiting int
	err := p.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM sage.execution_attempt WHERE state='executed_but_unrecorded'
		 AND action_id IS NULL AND operation='PRIVATE_OP'),
		(SELECT count(*) FROM sage.review_investigation WHERE state='waiting_operator'
		 AND owner='PRIVATE_OWNER' AND revision=1)`).Scan(&attempts, &waiting)
	require.NoError(t, err)
	require.Equal(t, 1, attempts)
	require.Equal(t, 1, waiting)
}

func TestMCPHandoffAttentionSourceFailureIsVisible(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	p := attentionFixture(t, mgr, "support", 42)
	s := handoffPublicServer(t, mgr)
	_, err := p.Exec(t.Context(), `ALTER TABLE sage.execution_attempt RENAME TO hidden_attempt`)
	require.NoError(t, err)
	ctx := mcp.WithPrincipal(t.Context(), mcp.Principal{Actor: "user:41", Role: "viewer"})
	got := handoffRead(t, s, ctx, "get_inbox", map[string]any{
		"attention": true, "kinds": []string{"advice"}}, false)
	require.Equal(t, true, got["lower_bound"])
	require.Equal(t, float64(1), got["total"])
	items, problems := got["items"].([]any), got["errors"].([]any)
	require.Len(t, items, 1)
	require.Len(t, problems, 1)
	require.Equal(t, false, items[0].(map[string]any)["actionable"])
	require.Contains(t, fmt.Sprint(items[0]), "9007199254740999")
	require.Equal(t, "support", problems[0].(map[string]any)["database"])
	require.Contains(t, fmt.Sprint(problems[0]), "could not check unsettled executions")
}

func TestMCPHandoffAttentionRecoveryEvidenceUnreadable(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	ctx := attentionReadAgent(t, []string{"invoices"})
	p, ok := mcp.PrincipalFromContext(ctx)
	require.True(t, ok)
	id := handoffDatabase(t, mgr, "invoices", 14, "failed", p.PrincipalID)
	s := handoffPublicServer(t, mgr)
	args := map[string]any{"database": "invoices", "handle": fmt.Sprintf("plan:%d", id)}
	pool := mgr.GetInstance("invoices").Pool
	_, err := pool.Exec(t.Context(), `ALTER TABLE sage.plan_step RENAME TO hidden_step`)
	require.NoError(t, err)
	got := handoffRead(t, s, ctx, "get_request_status", args, true)
	problem := got["error"].(map[string]any)
	require.Equal(t, "unavailable", problem["reason"])
	require.Equal(t, "wait", problem["next"])
	require.Equal(t, float64(30), problem["retry_after"])
	require.NotContains(t, problem["message"], "sage.plan_step")
	require.Nil(t, got["recovery"])
	require.Nil(t, got["state"])
	for _, need := range []string{"invoices", "get_request_status", "live database", "before"} {
		require.Contains(t, problem["message"], need)
	}
}

func TestMCPHandoffAttentionMissingFleetIsNotACleanReport(t *testing.T) {
	s := handoffPublicServer(t, nil)
	ctx := mcp.WithPrincipal(t.Context(), mcp.Principal{Actor: "user:41", Role: "operator"})
	args := map[string]any{"kinds": []string{"advice"}}
	require.Equal(t, float64(0), handoffRead(t, s, ctx, "get_inbox", args, false)["total"])
	args["attention"] = true
	got := handoffRead(t, s, ctx, "get_inbox", args, true)
	problem := got["error"].(map[string]any)
	require.Equal(t, "unavailable", problem["reason"])
	require.Contains(t, problem["message"], "inbox")
	require.Equal(t, "wait", problem["next"])
	require.Nil(t, got["total"])
}
