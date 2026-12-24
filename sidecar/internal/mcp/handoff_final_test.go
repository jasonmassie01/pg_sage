package mcp

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestHandoffManualRecoveryAfterFailure(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	p := agentPrincipalOf("restored")
	plan := handoffHalt(t, pool, p)
	args := fmt.Sprintf(`{"database":"orders","handle":"plan:%d"}`, plan)
	var action int64
	require.NoError(t, pool.QueryRow(t.Context(), `INSERT INTO sage.action_log
		(action_type, sql_executed, outcome) VALUES ('analyze','PRIVATE_COMMAND','success')
		RETURNING id`).Scan(&action))
	_, err := pool.Exec(t.Context(), `UPDATE sage.plan_step SET action_log_id = $1
		WHERE plan_id = $2 AND ordinal=2`, action, plan)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `UPDATE sage.plan_step SET resumed_at = now()
		WHERE plan_id = $1 AND ordinal=1`, plan)
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), `INSERT INTO sage.action_log(action_type, sql_executed,
		outcome) VALUES ('analyze','PRIVATE_COMMAND','rolled_back')`)
	require.NoError(t, err)
	url := urlFor(p)
	old := handoffHTTP(t, url, toolGetRequestStatus, args)
	require.Equal(t, "failed", objectMap(t, old["recovery"])["state"])
	require.Contains(t, old["outcome"].(string), "Rollback unconfirmed")
	_, err = pool.Exec(t.Context(), `UPDATE sage.action_log SET outcome='rolled_back'
		WHERE id=$1`, action)
	require.NoError(t, err)
	now := handoffHTTP(t, url, toolGetRequestStatus, args)
	require.Equal(t, "halted", now["state"])
	require.Equal(t, "reverted", objectMap(t, now["recovery"])["state"])
	require.Equal(t, fmt.Sprint(action), objectMap(t, now["recovery"])["action_id"])
	require.Contains(t, now["outcome"].(string), "against its baseline")
	require.NotContains(t, mustJSON(t, now), "PRIVATE_")
}

func TestHandoffPausedWaitSurfacesFailureWithoutAnotherEvent(t *testing.T) {
	pool, hub, urlFor := statusDB(t)
	p := agentPrincipalOf("waiting")
	plan := handoffHalt(t, pool, p)
	args := fmt.Sprintf(`{"database":"orders","handle":"plan:%d","timeout_seconds":20}`, plan)
	got := receiveHTTP(t, startHTTPWait(t, urlFor(p), args), 2*time.Second)
	verifyHandoffRecovery(t, got, fmt.Sprintf("plan:%d", plan))
	require.Zero(t, hub.count())
}

func TestHandoffPreservesLegacyAgentPlanStatus(t *testing.T) {
	for _, token := range []string{"old-token", ""} {
		pool, _, urlFor := statusDB(t)
		p := Principal{Kind: KindAgent, TokenID: token, Actor: "token:old",
			Scopes: []Scope{ScopeRead}}
		plan := handoffHalt(t, pool, p)
		origin, ref := proposer(WithPrincipal(t.Context(), p))
		require.Equal(t, "agent", string(origin))
		_, err := pool.Exec(t.Context(), `UPDATE sage.plan SET origin_ref=$1 WHERE id=$2`,
			ref, plan)
		require.NoError(t, err)
		args := fmt.Sprintf(`{"handle":"plan:%d"}`, plan)
		content, failure := httpTool(t, urlFor(p), toolGetRequestStatus, args)
		if failure != nil || content["state"] != "halted" {
			t.Fatal("the proposing legacy token cannot follow its own receipt")
		}
	}
}

func TestHandoffPlanAndChangeUseResolvedRegistration(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	p := agentPrincipalOf("scoped")
	p.Databases = []string{"orders"}
	plan := handoffHalt(t, pool, p)
	_, err := pool.Exec(t.Context(), `UPDATE sage.plan SET database_id=2 WHERE id=$1`, plan)
	require.NoError(t, err)
	row := queueRow(t, pool, p.PrincipalID)
	_, err = pool.Exec(t.Context(), `UPDATE sage.action_queue SET database_id=2 WHERE id=$1`, row)
	require.NoError(t, err)
	var receipt string
	require.NoError(t, pool.QueryRow(t.Context(), `INSERT INTO sage.decision
		(database_id, feature, intent, verdict, risk_tier, reason, evidence_id, principal_id)
		VALUES (2, 'mcp', 'optimize_query', 'parked', 'safe', 'test', gen_random_uuid()::text,
		$1) RETURNING evidence_id`, p.PrincipalID).Scan(&receipt))
	for _, handle := range []string{fmt.Sprintf("plan:%d", plan), "change:" + receipt,
		fmt.Sprintf("change_approval:%d", row)} {
		_, failure := httpTool(t, urlFor(p), toolGetRequestStatus,
			mustJSON(t, map[string]any{"handle": handle, "database": "orders"}))
		if failure == nil || failure["reason"] != "not_found" {
			t.Errorf("wrong registered database returned a requester status for %s", handle)
		}
	}
}

type handoffPartialInbox struct{ recordingBackend }

func (*handoffPartialInbox) Inbox(_ context.Context, req InboxRequest) (any, error) {
	return map[string]any{"items": []any{}, "total": 0, "lower_bound": true, "errors": []any{
		map[string]any{"kind": "plan_approval", "database": req.Database},
	}}, nil
}

func TestHandoffUnavailableSourceRemainsUnknown(t *testing.T) {
	server := NewServer(&handoffPartialInbox{}).WithDirectory(fleetOf("orders", "billing"))
	p := agentPrincipalOf("partial")
	p.Databases = []string{"orders"}
	result := handoffHTTP(t, httpServer(t, server, &p).URL, toolGetInbox,
		`{"database":"orders","kinds":["plan_approval"]}`)
	require.Equal(t, true, result["lower_bound"])
	require.Equal(t, float64(0), result["total"])
	require.Equal(t, "orders", objectMap(t, result["errors"].([]any)[0])["database"])
	require.NotContains(t, mustJSON(t, result), "billing")
}

func TestHandoffPolicyAndLinkedQueueRequireTheSameTarget(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	p := agentPrincipalOf("hold")
	p.Databases = []string{"orders"}
	var policy int64
	require.NoError(t, pool.QueryRow(t.Context(), `INSERT INTO sage.policy
		(database_id, version, doc, status, proposed_by, proposed_principal_id)
		VALUES (2, $1, '{}', 'proposed', $2, $3) RETURNING id`,
		time.Now().UnixNano()%1000000000+1000000, "mcp:"+p.Actor, p.PrincipalID).Scan(&policy))
	row := queueRow(t, pool, p.PrincipalID)
	_, err := pool.Exec(t.Context(), `UPDATE sage.action_queue SET database_id=2 WHERE id=$1`, row)
	require.NoError(t, err)
	var receipt string
	require.NoError(t, pool.QueryRow(t.Context(), `INSERT INTO sage.decision
		(database_id, feature, intent, verdict, risk_tier, reason, evidence_id, principal_id,
		queue_id) VALUES (1, 'mcp', 'optimize_query', 'queue_approval', 'safe', 'test',
		gen_random_uuid()::text, $1, $2) RETURNING evidence_id`, p.PrincipalID, row).Scan(&receipt))
	for _, handle := range []string{fmt.Sprintf("policy_exception:%d", policy), "change:" + receipt} {
		_, failure := httpTool(t, urlFor(p), toolGetRequestStatus,
			mustJSON(t, map[string]any{"handle": handle, "database": "orders"}))
		if failure == nil || failure["reason"] != "not_found" {
			t.Errorf("different registration returned status via %s", handle)
		}
	}
}
