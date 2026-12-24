package mcp

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A manual rollback changes the action log after the queue was verified.
// The reviewed rollback route does not overwrite that historical verification.
func handoffAction(t *testing.T, db *pgxpool.Pool, p Principal) (int64, []string) {
	t.Helper()
	q := queueRow(t, db, p.PrincipalID)
	var id int64
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO sage.action_log
		(action_type,sql_executed,outcome) VALUES ('analyze','PRIVATE_SQL','success')
		RETURNING id`).Scan(&id))
	_, err := db.Exec(t.Context(), `UPDATE sage.action_queue
		SET status='executed', verification_status='verified', action_log_id=$2 WHERE id=$1`, q, id)
	require.NoError(t, err)
	evidence := fmt.Sprintf("handoff-action-%d", id)
	_, err = db.Exec(t.Context(), `INSERT INTO sage.decision (feature, intent, verdict,
		risk_tier, reason, evidence_id, principal_id, action_log_id, queue_id) VALUES
		('mcp','optimize_query','execute','safe','PRIVATE_REASON',$1,$2,$3,NULL),
		('mcp','optimize_query','queue_approval','safe','PRIVATE_REASON',$1||'-q',$2,NULL,$4)`,
		evidence, p.PrincipalID, id, q)
	require.NoError(t, err)
	return id, []string{fmt.Sprintf("change_approval:%d", q), "change:" + evidence,
		"change:" + evidence + "-q"}
}

func TestHandoffActionReversalSupersedesEarlierVerification(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	p := agentPrincipalOf("manual")
	id, handles := handoffAction(t, pool, p)
	url := urlFor(p)
	for _, tc := range []struct{ outcome, state string }{
		{"rolling_back", "unknown"}, {"rollback_failed", "failed"},
		{"rollback_skipped", "unknown"}, {"rollback_withheld", "unknown"},
		{"rolled_back", "rolled_back"}, {"reverted", "rolled_back"},
		{"already_restored", "rolled_back"},
	} {
		_, err := pool.Exec(t.Context(), `UPDATE sage.action_log SET outcome=$2,
			rollback_reason='PRIVATE_REASON' WHERE id=$1`, id, tc.outcome)
		require.NoError(t, err)
		for _, handle := range handles {
			args := mustJSON(t, map[string]any{"database": "orders", "handle": handle})
			got := handoffHTTP(t, url, toolGetRequestStatus, args)
			if got["state"] != tc.state {
				t.Errorf("%s still reports %v after %s", handle, got["state"], tc.outcome)
				continue
			}
			require.Equal(t, fmt.Sprint(id), got["action_id"])
			require.Equal(t, fmt.Sprintf("#/actions?action=%d&database=orders", id), got["href"])
			require.Equal(t, tc.outcome, got["action_outcome"])
			require.NotContains(t, mustJSON(t, got), "PRIVATE_")
			if tc.state == "rolled_back" {
				require.Contains(t, got["outcome"].(string), "baseline")
			} else {
				require.Contains(t, got["outcome"].(string), "unconfirmed")
			}
		}
	}
}

func TestHandoffAnotherActionCannotClaimThisReceipt(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	p := agentPrincipalOf("untouched")
	_, handles := handoffAction(t, pool, p)
	_, err := pool.Exec(t.Context(), `INSERT INTO sage.action_log
		(action_type,sql_executed,outcome) VALUES ('analyze','PRIVATE_SQL','rollback_failed')`)
	require.NoError(t, err)
	for i, handle := range handles {
		args := mustJSON(t, map[string]any{"database": "orders", "handle": handle})
		got := handoffHTTP(t, urlFor(p), toolGetRequestStatus, args)
		want := "verified"
		if i == 1 {
			want = "executed"
		}
		require.Equal(t, want, got["state"])
		require.NotContains(t, got, "recovery")
	}
}

func TestHandoffLedgerFollowsExecutorActionLink(t *testing.T) {
	db, _, urlFor := statusDB(t)
	p := agentPrincipalOf("link")
	var decision int64
	var receipt string
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO sage.decision
		(database_id, feature, intent, verdict, risk_tier, reason, evidence_id, principal_id)
		VALUES (1, 'mcp', 'optimize_query', 'execute', 'safe', 'test', gen_random_uuid()::text,
		$1) RETURNING id, evidence_id`, p.PrincipalID).Scan(&decision, &receipt))
	var id int64
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO sage.action_log
		(action_type,sql_executed,outcome,decision_id,database_id)
		VALUES ('analyze','PRIVATE_SQL','rollback_failed',$1,1) RETURNING id`,
		decision).Scan(&id))
	args := mustJSON(t, map[string]any{"database": "orders", "handle": "change:" + receipt})
	url := urlFor(p)
	got := handoffHTTP(t, url, toolGetRequestStatus, args)
	require.Equal(t, "failed", got["state"])
	require.Equal(t, fmt.Sprint(id), got["action_id"])
	require.Contains(t, got["outcome"].(string), "unconfirmed")
	_, err := db.Exec(t.Context(), `INSERT INTO sage.action_log
		(action_type,sql_executed,outcome,decision_id,database_id)
		VALUES ('analyze','PRIVATE_SQL','rolled_back',$1,1)`, decision)
	require.NoError(t, err)
	got = handoffHTTP(t, url, toolGetRequestStatus, args)
	require.Equal(t, "unknown", got["state"])
	require.NotContains(t, got, "action_id", "do not guess which action was restored")
	require.Equal(t, "get_outcomes", objectMap(t, got["next"])["tool"])
	require.Equal(t, map[string]any{"database": "orders", "evidence": receipt},
		objectMap(t, got["next"])["arguments"])
}

func TestHandoffForeignActionCannotSatisfyAReceipt(t *testing.T) {
	db, _, urlFor := statusDB(t)
	p := agentPrincipalOf("foreign")
	p.Databases = []string{"orders"}
	id, handles := handoffAction(t, db, p)
	_, err := db.Exec(t.Context(), `UPDATE sage.action_log SET database_id=2,
		outcome='rolled_back' WHERE id=$1`, id)
	require.NoError(t, err)
	for _, handle := range handles {
		args := mustJSON(t, map[string]any{"database": "orders", "handle": handle})
		_, failure := httpTool(t, urlFor(p), toolGetRequestStatus, args)
		if failure == nil || failure["reason"] != "not_found" {
			t.Errorf("a receipt pointing outside this registration was returned for %s", handle)
		}
	}
}

func TestHandoffExecutionFailureIsNotAnApproval(t *testing.T) {
	db, _, urlFor := statusDB(t)
	p := agentPrincipalOf("failure")
	id, handles := handoffAction(t, db, p)
	_, err := db.Exec(t.Context(), `UPDATE sage.action_log SET outcome='failed' WHERE id=$1`, id)
	require.NoError(t, err)
	for _, handle := range handles {
		args := mustJSON(t, map[string]any{"database": "orders", "handle": handle})
		got := handoffHTTP(t, urlFor(p), toolGetRequestStatus, args)
		require.Equal(t, "failed", got["state"])
		require.Equal(t, fmt.Sprint(id), got["action_id"])
		require.Equal(t, "failed", got["action_outcome"])
		require.Contains(t, got["outcome"].(string), "action history")
		require.NotContains(t, mustJSON(t, got), "PRIVATE_")
	}
}
