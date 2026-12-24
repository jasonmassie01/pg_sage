package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// The lifecycle can finish after the user resumes a failed check. In that
// case the check and any dependent work are skipped, even on a completed plan.
func completedPlan(t *testing.T, pool *pgxpool.Pool, p Principal, states ...string) string {
	t.Helper()
	var id int64
	require.NoError(t, pool.QueryRow(t.Context(), `INSERT INTO sage.plan
        (goal, origin, origin_ref, status, plan_hash, created_by)
        VALUES ('PRIVATE_GOAL', 'agent', $1, 'completed', repeat('a',64), $2) RETURNING id`,
		p.PrincipalID, "mcp:"+p.Actor).Scan(&id))
	tag, err := pool.Exec(t.Context(), `INSERT INTO sage.plan_step (plan_id, ordinal, kind,
        metric, expected_direction, expected_source, deadline_minutes, on_improved,
        on_no_change, on_regressed, on_inconclusive, on_expired, state, state_reason)
        SELECT $1, n, 'check', 'readback', 'none', 'none', 5, 'keep', 'keep',
        'halt_ask', 'halt_ask', 'halt_ask', step, 'PRIVATE_REASON'
        FROM unnest($2::text[]) WITH ORDINALITY AS history(step, n)`, id, states)
	require.NoError(t, err)
	require.Equal(t, int64(len(states)), tag.RowsAffected())
	return fmt.Sprintf("plan:%d", id)
}

func TestHandoffCompletedPlanNeedsStageEvidence(t *testing.T) {
	pool, hub, urlFor := statusDB(t)
	agent := agentPrincipalOf("history")
	for _, tc := range []struct {
		name   string
		states []string
		want   []string
	}{
		{"missing", nil, []string{"No stage evidence", "get_plan"}},
		{"resumed", []string{"skipped", "skipped"}, []string{"0 kept", "2 skipped", "get_plan"}},
		{"mixed", []string{"reverted", "skipped", "kept"},
			[]string{"1 kept", "1 skipped", "1 reverted", "get_plan"}},
		{"reversed", []string{"reverted"}, []string{"0 kept", "1 reverted", "get_plan"}},
		{"unsettled", []string{"failed", "pending", "kept"},
			[]string{"1 kept", "2 unresolved", "get_plan"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle := completedPlan(t, pool, agent, tc.states...)
			for _, tool := range []string{toolGetRequestStatus, toolWaitForDecision} {
				args := mustJSON(t, map[string]any{"database": "orders", "handle": handle})
				got := handoffHTTP(t, urlFor(agent), tool, args)
				require.Equal(t, handle, got["handle"])
				require.Equal(t, "orders", got["database"])
				require.Equal(t, "person", got["decided_by_kind"])
				require.Equal(t, "completed", got["state"])
				require.Nil(t, got["next"])
				require.NotContains(t, got["outcome"].(string), "every step ran")
				require.NotContains(t, mustJSON(t, got), "PRIVATE_")
				for _, text := range tc.want {
					require.Contains(t, got["outcome"].(string), text)
				}
				_, denied := httpTool(t, urlFor(agentPrincipalOf("other")), tool, args)
				require.Equal(t, "not_found", denied["reason"])
				require.NotContains(t, mustJSON(t, denied), "kept")
			}
		})
	}
	require.Zero(t, hub.count(), "a completed plan must not leave a listener behind")
}

func TestHandoffCompletedPlanKeptOnlyReads(t *testing.T) {
	pool, hub, urlFor := statusDB(t)
	p := agentPrincipalOf("limits")
	states := make([]string, 50)
	for i := range states {
		states[i] = "kept"
	}
	handle := completedPlan(t, pool, p, states...)
	args := mustJSON(t, map[string]any{"database": "orders", "handle": handle,
		"timeout_seconds": 10})
	url := urlFor(p)
	a, b := startHTTPWait(t, url, args), startHTTPWait(t, url, args)
	for _, result := range []<-chan map[string]any{a, b} {
		got := receiveHTTP(t, result, 4*time.Second)
		require.Equal(t, handle, got["handle"])
		require.Equal(t, "completed", got["state"])
		require.Equal(t, "every step ran and was judged", got["outcome"])
		require.Nil(t, got["next"])
		require.Nil(t, got["stages"])
		require.Nil(t, got["href"])
		require.Nil(t, got["inspect"])
		require.Nil(t, got["skipped_stages"])
	}
	require.Zero(t, hub.count())
	var count int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.plan_step s
        JOIN sage.plan p ON s.plan_id = p.id WHERE 'plan:' || p.id::text=$1
        AND s.state='kept' AND p.status = 'completed'`, handle).Scan(&count))
	require.Equal(t, 50, count, "two simultaneous waiters must not alter the plan")
}

func TestHandoffCompletedPlanUnavailableProof(t *testing.T) {
	pool, _, _ := statusDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	row, err := readPlanStatus(ctx, pool, 1)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, RequestRecord{}, row)
	require.NotContains(t, planState("completed").Outcome, "every step ran",
		"a plan status by itself is not step evidence")
}

func TestHandoffCompletedPlanReportsPartialWork(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	agent := agentPrincipalOf("partial")
	handle := completedPlan(t, pool, agent, "skipped", "kept", "skipped", "reverted", "failed")
	args := mustJSON(t, map[string]any{"handle": handle, "database": "orders"})
	for _, tool := range []string{toolGetRequestStatus, toolWaitForDecision} {
		got := handoffHTTP(t, urlFor(agent), tool, args)
		require.Equal(t, map[string]any{"kept": float64(1), "skipped": float64(2),
			"reverted": float64(1), "unresolved": float64(1)}, got["stages"])
		require.Equal(t, "#/actions?tab=plans&plan="+handle[5:]+"&database=orders", got["href"])
		require.Nil(t, got["next"], "terminal status must not schedule a new poll")
	}
	empty := completedPlan(t, pool, agent)
	content := handoffHTTP(t, urlFor(agent), toolGetRequestStatus, mustJSON(t,
		map[string]any{"handle": empty, "database": "orders"}))
	require.Equal(t, map[string]any{"kept": float64(0), "skipped": float64(0),
		"reverted": float64(0), "unresolved": float64(0)}, content["stages"])
	require.Equal(t, "#/actions?tab=plans&plan="+empty[5:]+"&database=orders", content["href"])
	require.Nil(t, content["skipped_stages"])
	inspect := objectMap(t, content["inspect"])
	require.Equal(t, "get_plan", inspect["tool"])
	require.Equal(t, "orders", objectMap(t, inspect["arguments"])["database"])
}

type checkHistory struct {
	event, detail string
	old           bool
}

var failedCheck = checkHistory{"step_executed",
	`{"from":"pending","to":"failed","passed":false,"reason":"PRIVATE_DETAILS"}`, false}

func saveCheckHistory(t *testing.T, pool *pgxpool.Pool, handle string, ordinal int,
	kind, reason, verdict string, resumed bool, events ...checkHistory) {
	t.Helper()
	ctx := t.Context()
	for _, event := range events {
		tag, err := pool.Exec(ctx, `INSERT INTO sage.plan_event
            (plan_id,step_id,kind,plan_hash,actor,detail)
            SELECT p.id,s.id,$3,CASE WHEN $4 THEN repeat('b',64) ELSE p.plan_hash END,
                'PRIVATE_ACTOR',jsonb_build_object('ordinal',s.ordinal) || $5::jsonb
            FROM sage.plan p JOIN sage.plan_step s ON s.plan_id=p.id
            WHERE 'plan:' || p.id::text=$1 AND s.ordinal=$2`,
			handle, ordinal, event.event, event.old, event.detail)
		require.NoError(t, err)
		require.Equal(t, int64(1), tag.RowsAffected())
	}
	tag, err := pool.Exec(ctx, `UPDATE sage.plan_step SET kind=$3,state_reason=$4,
        verdict=NULLIF($5,''),resumed_at=CASE WHEN $6 THEN clock_timestamp() END
        WHERE 'plan:' || plan_id::text=$1 AND ordinal=$2`, handle, ordinal, kind, reason,
		verdict, resumed)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
}

func TestHandoffCompletedPlanExplainsConfirmedSkips(t *testing.T) {
	pool, hub, urlFor := statusDB(t)
	agent := agentPrincipalOf("resumed-history")
	handle := completedPlan(t, pool, agent, "skipped", "skipped", "kept", "reverted", "skipped")
	saveCheckHistory(t, pool, handle, 1, "check", "PRIVATE_REASON", "", true, failedCheck)
	for ordinal, reason := range map[int]string{2: "predecessor_skipped", 5: "predecessor_reverted"} {
		detail := mustJSON(t, map[string]any{"from": "pending", "to": "skipped", "reason": reason})
		saveCheckHistory(t, pool, handle, ordinal, "action", reason, "", false,
			checkHistory{"verdict", detail, false})
	}
	want := []any{
		map[string]any{"ordinal": float64(1), "reason": "check_failed_then_resumed"},
		map[string]any{"ordinal": float64(2), "reason": "predecessor_skipped"},
		map[string]any{"ordinal": float64(5), "reason": "predecessor_reverted"},
	}
	args := mustJSON(t, map[string]any{"handle": handle, "database": "orders"})
	id, err := strconv.Atoi(handle[5:])
	require.NoError(t, err)
	for _, tool := range []string{toolGetRequestStatus, toolWaitForDecision} {
		got := handoffHTTP(t, urlFor(agent), tool, args)
		require.Equal(t, want, got["skipped_stages"])
		require.Contains(t, got["outcome"].(string), "failed check 1")
		require.NotContains(t, mustJSON(t, got), "PRIVATE_")
		inspect := map[string]any{"tool": "get_plan",
			"arguments": map[string]any{"plan_id": float64(id), "database": "orders"}}
		require.Equal(t, inspect, got["inspect"])
		require.Nil(t, got["next"])
		_, denied := httpTool(t, urlFor(agentPrincipalOf("peer")), tool, args)
		require.Equal(t, "not_found", denied["reason"])
		require.NotContains(t, mustJSON(t, denied), "predecessor")
		require.Nil(t, denied["inspect"])
	}
	require.Zero(t, hub.count())
}

func TestHandoffCompletedPlanAvoidsGuessing(t *testing.T) {
	pool, _, urlFor := statusDB(t)
	agent := agentPrincipalOf("uncertain")
	stale := checkHistory{"step_executed", failedCheck.detail, true}
	malformed := checkHistory{"step_executed",
		`{"from":"pending","to":"failed","passed":"false"}`, false}
	wrongOrdinal := checkHistory{"step_executed",
		`{"from":"pending","to":"failed","passed":false,"ordinal":7}`, false}
	passed := checkHistory{"step_executed", `{"from":"pending","to":"kept","passed":true}`, false}
	for _, tc := range []struct {
		name, kind, reason, verdict string
		resumed                     bool
		events                      []checkHistory
	}{
		{"missing", "check", "PRIVATE_REASON", "", true, nil},
		{"marker only", "check", "predecessor_skipped", "", false, nil},
		{"old plan", "check", "", "", true, []checkHistory{stale}},
		{"different step", "check", "", "", true, []checkHistory{wrongOrdinal}},
		{"noncheck", "action", "", "", true, []checkHistory{failedCheck}},
		{"no resume", "check", "", "", false, []checkHistory{failedCheck}},
		{"expired", "check", "", "expired", true, []checkHistory{failedCheck}},
		{"invalid boolean", "check", "", "", true, []checkHistory{malformed}},
		{"contradictory", "check", "", "", true, []checkHistory{passed, failedCheck}},
		{"duplicate", "check", "", "", true, []checkHistory{failedCheck, failedCheck}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handle := completedPlan(t, pool, agent, "skipped")
			saveCheckHistory(t, pool, handle, 1, tc.kind, tc.reason, tc.verdict,
				tc.resumed, tc.events...)
			args := mustJSON(t, map[string]any{"database": "orders", "handle": handle})
			got := handoffHTTP(t, urlFor(agent), toolGetRequestStatus, args)
			require.Equal(t, []any{map[string]any{"ordinal": float64(1)}}, got["skipped_stages"])
			require.NotContains(t, got["outcome"].(string), "failed")
			require.NotContains(t, mustJSON(t, got), "PRIVATE_")
			require.Contains(t, got["outcome"].(string), "1 skipped")
		})
	}
}

func TestHandoffCompletedPlanBindsFailedCheckToResume(t *testing.T) {
	pool, hub, urlFor := statusDB(t)
	agent := agentPrincipalOf("prior-attempt")
	handle := completedPlan(t, pool, agent, "skipped", "skipped", "skipped", "skipped")
	for n := 1; n <= 4; n++ {
		saveCheckHistory(t, pool, handle, n, "check", "PRIVATE_REASON", "", true, failedCheck)
	}
	// A resume before the recorded attempt and a conflicting execution link
	// are both insufficient to explain the final skip.
	tag, err := pool.Exec(t.Context(), `UPDATE sage.plan_step SET
        resumed_at=CASE WHEN ordinal=1 THEN 'epoch'::timestamptz ELSE resumed_at END,
        action_log_id=CASE WHEN ordinal=3 THEN 42 ELSE NULL END
        WHERE 'plan:' || plan_id::text=$1`, handle)
	require.NoError(t, err)
	require.Equal(t, int64(4), tag.RowsAffected())
	args := mustJSON(t, map[string]any{"handle": handle, "database": "orders"})
	url := urlFor(agent)
	a, b := startHTTPWait(t, url, args), startHTTPWait(t, url, args)
	for _, result := range []<-chan map[string]any{a, b} {
		got := receiveHTTP(t, result, 4*time.Second)
		require.Equal(t, []any{
			map[string]any{"ordinal": float64(1)},
			map[string]any{"ordinal": float64(2), "reason": "check_failed_then_resumed"},
			map[string]any{"ordinal": float64(3)},
			map[string]any{"ordinal": float64(4), "reason": "check_failed_then_resumed"},
		}, got["skipped_stages"])
		require.Contains(t, got["outcome"].(string), "failed checks 2, 4")
		require.NotContains(t, mustJSON(t, got), "PRIVATE_")
		require.Nil(t, got["next"])
	}
	require.Zero(t, hub.count())
}

// The plan tool consumes a JSON integer. Use the production store for the
// actual inspection, alongside the production request status reader.
type inspectionReader struct {
	planBackend
	*RequestStatusReader
	store *changeplan.Store
}

func (r *inspectionReader) GetPlan(ctx context.Context, database string,
	id int64) (changeplan.Detail, error) {
	if database != "orders" {
		return changeplan.Detail{}, changeplan.ErrNotFound
	}
	return r.store.Detail(ctx, id)
}

// Unlike post's generic map decoding, preserve integer literals in both
// response representations. A float64 round trip could silently select a peer.
func losslessTool(t *testing.T, url, name, args string) map[string]any {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", url,
		strings.NewReader(toolCall(name, args)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var reply struct {
		Result struct {
			StructuredContent map[string]any
			Content           []struct{ Text string }
			IsError           bool
		}
	}
	decoder := json.NewDecoder(resp.Body)
	decoder.UseNumber()
	require.NoError(t, decoder.Decode(&reply))
	require.False(t, reply.Result.IsError)
	require.Len(t, reply.Result.Content, 1)
	decoder = json.NewDecoder(strings.NewReader(fencedPayload(t, name, reply.Result.Content[0].Text)))
	decoder.UseNumber()
	var text map[string]any
	require.NoError(t, decoder.Decode(&text))
	require.Equal(t, reply.Result.StructuredContent, text)
	return text
}

func TestHandoffCompletedPlanInspectionKeepsInt64(t *testing.T) {
	_, pool := newPostgresIntentAccess(t)
	agent := agentPrincipalOf("exact-identifiers")
	status := NewRequestStatusReader(func(_ context.Context, db string) (*pgxpool.Pool, error) {
		if db != "orders" {
			return nil, ErrRequestNotFound
		}
		return pool, nil
	})
	reader := &inspectionReader{RequestStatusReader: status, store: changeplan.NewStore(pool)}
	server := NewServer(reader).WithDirectory(fleetOf("orders")).WithDecisionEvents(newFakeHub())
	url := httpServer(t, server, &agent).URL
	for _, id := range []int64{9007199254740992, 9007199254740993, 9223372036854775807} {
		decimal := strconv.FormatInt(id, 10)
		tag, err := pool.Exec(t.Context(), `INSERT INTO sage.plan
            (id,goal,origin,origin_ref,status,plan_hash,created_by)
            VALUES ($1, $2, 'agent', $3, 'completed',repeat('a',64), $4)`,
			id, "operation "+decimal, agent.PrincipalID, "mcp:"+agent.Actor)
		require.NoError(t, err)
		require.Equal(t, int64(1), tag.RowsAffected())
		args := mustJSON(t, map[string]any{"handle": "plan:" + decimal, "database": "orders"})
		for _, tool := range []string{toolGetRequestStatus, toolWaitForDecision} {
			got := losslessTool(t, url, tool, args)
			require.Equal(t, "plan:"+decimal, got["handle"])
			require.Equal(t, "#/actions?tab=plans&plan="+decimal+"&database=orders", got["href"])
			inspect := objectMap(t, got["inspect"])
			require.Equal(t, "get_plan", inspect["tool"])
			in := objectMap(t, inspect["arguments"])
			require.Equal(t, json.Number(decimal), in["plan_id"])
			require.Equal(t, "orders", in["database"])
			detail := losslessTool(t, url, inspect["tool"].(string), mustJSON(t, in))
			require.Equal(t, "orders", detail["database"])
			plan := objectMap(t, detail["plan"])
			require.Equal(t, json.Number(decimal), plan["id"])
			require.Equal(t, "operation "+decimal, plan["goal"])
		}
	}
}
