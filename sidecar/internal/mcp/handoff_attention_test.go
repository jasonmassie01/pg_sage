package mcp

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestHandoffAttentionAdvertisedAsOptionalRead(t *testing.T) {
	tool := inboxTool(t)
	var schema struct {
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	require.NoError(t, json.Unmarshal(tool.InputSchema, &schema))
	require.Len(t, schema.Required, 0)
	require.Equal(t, "boolean", schema.Properties["attention"]["type"])
	require.Contains(t, tool.Description, "attention")
	require.Contains(t, tool.Description, "lower_bound")
	require.Contains(t, tool.Description, "never approves")
}

func TestHandoffAttentionRejectAmbiguity(t *testing.T) {
	b := &inboxRecordingBackend{}
	s := NewServer(b).WithDirectory(fleetOf("orders"))
	for _, bad := range []string{`"true"`, `1`, `null`, `{}`, `[]`, `false,"attention":true`,
		`true,"Attention":false`, `true,"databases":["billing"]`, `true,"approve":true`} {
		got := callTool(s, waitAgentCtx("a1"), toolGetInbox, `{"attention":`+bad+`}`)
		mustFail(t, got, "invalid_arguments")
	}
	require.Equal(t, 0, b.calls)
}

func TestHandoffAttentionStatusOutage(t *testing.T) {
	backend := newStatusBackend()
	backend.fail(errStoreDown)
	s := waitServer(backend, newFakeHub())
	for _, tool := range []string{toolGetRequestStatus, toolWaitForDecision} {
		got := callTool(s, waitAgentCtx("a1"), tool,
			`{"database":"orders","handle":"plan:7"}`)
		d := mustFail(t, got, "unavailable")
		require.NotContains(t, d["message"], "connection refused")
		require.Equal(t, "wait", d["next"])
		require.Equal(t, float64(30), d["retry_after"])
		for _, need := range []string{"orders", "plan:7", "get_request_status", "live database"} {
			require.Contains(t, d["message"], need)
		}
	}
}

func TestHandoffAttentionLostEvidenceWhileWatching(t *testing.T) {
	backend, hub := newStatusBackend(), newFakeHub()
	backend.set("change_approval:7", ownedBy("a1", "pending", false))
	done := startWait(waitServer(backend, hub), waitAgentCtx("a1"), waitArgs)
	// Subscription intentionally precedes the initial read. Wait for the
	// completed read before failing the store to isolate the mid-wait path.
	deadline := time.Now().Add(time.Second)
	for backend.readCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	require.Equal(t, 1, backend.readCount())
	backend.fail(errStoreDown)
	hub.publish()
	content := mustSucceed(t, receive(t, done, time.Second))
	require.Equal(t, "unknown", content["state"])
	require.Equal(t, "orders", content["database"])
	next := objectMap(t, content["next"])
	require.Equal(t, toolGetRequestStatus, next["tool"])
	require.Equal(t, map[string]any{"database": "orders", "handle": "change_approval:7"},
		next["arguments"])
	require.NotContains(t, content["outcome"], "connection refused")
	require.Contains(t, content["outcome"], "live database")
	require.Contains(t, content["outcome"], "before")
	require.Equal(t, 0, hub.count())
}

func TestHandoffAttentionCannotWidenAnOutcomeReceipt(t *testing.T) {
	b := &outcomesRecordingBackend{}
	s := NewServer(b).WithDirectory(fleetOf("orders"))
	ctx := waitAgentCtx("a1")
	for _, bad := range []string{`""`, `" "`, `null`, `true`, `"a","evidence":""`} {
		got := callTool(s, ctx, toolGetOutcomes, `{"database":"orders","evidence":`+bad+`}`)
		if got.err == nil || got.err["reason"] != "invalid_arguments" {
			t.Errorf("a blank or ambiguous receipt reached get_outcomes: %s", bad)
		}
	}
	require.Equal(t, 0, b.calls)
	mustSucceed(t, callTool(s, ctx, toolGetOutcomes, `{"database":"orders"}`))
	require.Equal(t, 1, b.calls)
	require.Equal(t, "orders", b.last.Database)
	require.Equal(t, "", b.last.Evidence)
}
