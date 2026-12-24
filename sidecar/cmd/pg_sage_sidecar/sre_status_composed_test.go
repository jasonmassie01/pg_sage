package main

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Use the mounted MCP HTTP handler for both tools. Every token has access
// to the database, but only callers that requested the item may track it.
// The queue tests exercise concurrent enqueue. The order here matters.
func TestComposedSRETracksReturnedApprovalHandle(t *testing.T) {
	f := newM5FixtureOn(t, testdb.CreateDatabase(t, "mcp_status"))
	inv := map[string]any{"database": "m5_db", "investigation_id": string(f.inv.ID)}
	code, p, problem := f.mcpTool(t, f.operator, "sre_propose_action", inv)
	if problem != nil || code != http.StatusOK || p["state"] != "proposed" || p["id"] == nil {
		t.Fatalf("propose HTTP %d state=%v error=%v", code, p["state"], problem)
	}
	req := map[string]any{"database": "m5_db", "proposal_id": p["id"]}
	other := m5Token(t, f.pool, mcpScopes(true))
	first := trackComposedApproval(t, f, f.operator, req)
	for _, token := range []string{other, f.viewer} {
		code, result, problem := f.mcpTool(t, token, "get_request_status", first)
		if code != http.StatusOK || result != nil || problem["reason"] != "not_found" {
			t.Fatalf("unrelated caller saw HTTP %d state=%v reason=%v",
				code, result["state"], problem["reason"])
		}
	}
	for _, token := range []string{other, f.operator} {
		args := trackComposedApproval(t, f, token, req)
		if args["handle"] != first["handle"] || f.queueRows(t) != 1 {
			t.Fatal("repeated request did not preserve the sole queue identity")
		}
	}
	assertM5HolderActive(t, f.pool, f.chain)
	select {
	case <-f.chain.done:
		t.Fatal("an approval request or status read interrupted the live blocker")
	default:
	}
}

func trackComposedApproval(t *testing.T, f *m5Fixture, token string,
	req map[string]any) map[string]any {
	t.Helper()
	code, out, failure := f.mcpTool(t, token, "sre_request_execution", req)
	approval, _ := out["approval"].(map[string]any)
	queue, _ := approval["queue_id"].(float64)
	status, _ := out["status"].(map[string]any)
	args, _ := status["arguments"].(map[string]any)
	wait, _ := out["wait"].(map[string]any)
	waitArgs, _ := wait["arguments"].(map[string]any)
	if code != http.StatusOK || failure != nil || out["state"] != "requested" || queue <= 0 ||
		out["handle"] != fmt.Sprintf("change_approval:%.0f", queue) ||
		args["handle"] != out["handle"] || args["database"] != "m5_db" ||
		status["tool"] != "get_request_status" || wait["tool"] != "wait_for_decision" ||
		waitArgs["database"] != args["database"] || waitArgs["handle"] != out["handle"] ||
		out["approval_url"] == nil {
		t.Fatalf("untrackable approval HTTP %d queue=%.0f status=%v error=%v",
			code, queue, status, failure)
	}
	code, result, failure := f.mcpTool(t, token, status["tool"].(string), args)
	next, _ := result["next"].(map[string]any)
	// This mounted caller uses the agent toolset, which presents the shared run
	// state and a repeatable read, including the same scoped arguments.
	nextArgs, _ := next["arguments"].(map[string]any)
	if code != http.StatusOK || failure != nil || result["state"] != "waiting" ||
		result["handle"] != out["handle"] || result["database"] != "m5_db" ||
		next["tool"] != "get_request_status" || nextArgs["handle"] != out["handle"] ||
		nextArgs["database"] != args["database"] {
		t.Fatalf("unreadable handle HTTP %d state=%v error=%v", code, result["state"], failure)
	}
	return args
}
