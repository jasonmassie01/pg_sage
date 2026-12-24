package mcp

import (
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A repeated or null field must not silently turn exact, scoped reads into
// unrelated fleet work. Record actual dispatches, including failed attempts.
// No DB is needed here. These calls have to fail before a backend can run.
func TestHandoffExactReadArguments(t *testing.T) {
	fixture := newAllToolsBackend()
	server := fixture.server().WithDirectory(fleetOf("orders", "billing"))
	for _, tc := range []struct{ tool, args string }{
		{toolGetInbox, `{"database":"orders","database":null}`},
		{toolGetInbox, `{"database":"orders","DATABASE":"billing"}`},
		{toolGetInbox, `{"database":"orders","kinds":null}`},
		{toolGetOutcomes, `{"database":"orders","database":"billing"}`},
		{toolWhyNot, `{"database":"orders","finding_id":null}`},
		{toolWhyNot, `{"database":"orders","finding_id":7,"finding_id":8}`},
		{toolGetRequestStatus, `{"database":"orders","handle":"plan:1","handle":"plan:2"}`},
		{toolWaitForDecision, `{"database":"orders","database":"billing","handle":"plan:1"}`},
		{"get_ledger", `{"database":"orders","filter":{"database_id":2}}`},
		{"get_ledger", `{"database":"orders","filter":{"evidence":"not-a-key"}}`},
		{"get_ledger", `{"database":"orders","filter":{"evidence_id":""}}`},
		{"get_ledger", `{"database":"orders","filter":{"evidence_id":null}}`},
		{"get_ledger", `{"database":"orders","filter":{"limit":1,"limit":1000}}`},
	} {
		got := callTool(server, operatorContext(t.Context()), tc.tool, tc.args)
		if got.err == nil || got.err["reason"] != "invalid_arguments" {
			t.Errorf("%s silently accepted ambiguous input %s", tc.tool, tc.args)
		}
	}
	require.Zero(t, fixture.calls(), "ambiguous reads must not reach the backend")
}

func TestHandoffWhyNotKeepsScopeAndUnknowns(t *testing.T) {
	backend := &whyNotRecordingBackend{result: map[string]any{"database": "orders",
		"finding_id": "17", "links": []any{map[string]any{"name": "observed",
			"status": "unknown", "sentence": "Observation data is unavailable."}}}}
	server := NewServer(backend).WithDirectory(fleetOf("orders", "billing"))
	ctx := restricted("orders")
	got := mustSucceed(t, callTool(server, ctx, toolWhyNot,
		`{"database":"orders","finding_id":17}`))
	require.Equal(t, "orders", backend.last.Database)
	require.Equal(t, int64(17), backend.last.FindingID)
	require.Equal(t, "orders", got["database"])
	require.Equal(t, "17", got["finding_id"])
	require.Equal(t, "unknown", objectMap(t, got["links"].([]any)[0])["status"])
	mustFail(t, callTool(server, ctx, toolWhyNot, `{"database":"billing","finding_id":17}`),
		"database_not_permitted")
	require.Equal(t, 1, backend.calls)
}

func TestHandoffLedgerDistinguishesRegisteredDatabaseIDs(t *testing.T) {
	access, pool := newPostgresIntentAccess(t)
	_, err := pool.Exec(t.Context(), `INSERT INTO sage.decision
		(database_id, feature, intent, verdict, risk_tier, reason, evidence_id)
		VALUES (1, 'scoped_test', 'read', 'parked', 'safe', 'test', 'visible-1'),
		(2, 'scoped_test', 'read', 'parked', 'safe', 'test', 'private-2'),
		(NULL, 'scoped_test', 'read', 'parked', 'safe', 'test', 'local')`)
	require.NoError(t, err)
	server := NewServer(&handoffLedger{store: access}).WithDirectory(fleetOf("orders", "billing"))
	for _, args := range []string{
		`{"database":"orders","filter":{"feature":"scoped_test"}}`,
		`{"database_id":1,"filter":{"feature":"scoped_test"}}`,
	} {
		got := mustSucceed(t, callTool(server, restricted("orders"), "get_ledger", args))
		require.NotContains(t, mustJSON(t, got), "private-2")
		require.Contains(t, mustJSON(t, got), "visible-1")
		require.Contains(t, mustJSON(t, got), "local")
		require.Equal(t, "orders", got["database"])
	}
}

func TestHandoffToolDiscoveryTeachesTheNextRead(t *testing.T) {
	tools := NewServer(&recordingBackend{}).Tools()
	for name, words := range map[string][]string{
		"get_ledger":         {"evidence_id", "truncated", "get_outcomes"},
		toolGetInbox:         {"errors", "lower_bound", "truncated", "recovery"},
		toolGetRequestStatus: {"recovery", "database", "not_found"},
		toolWaitForDecision:  {"recovery", "timeout_seconds"},
	} {
		tool := toolIn(t, tools, name)
		for _, word := range words {
			require.Contains(t, tool.Description, word, name)
		}
		require.True(t, tool.Annotations.ReadOnlyHint, name)
	}
	schema := decodeSchema(t, toolIn(t, tools, "get_ledger").InputSchema)
	filter := objectMap(t, objectMap(t, schema["properties"])["filter"])
	require.Equal(t, false, filter["additionalProperties"])
	fields := objectMap(t, filter["properties"])
	require.Equal(t, "string", objectMap(t, fields["evidence_id"])["type"])
	require.Equal(t, json.Number("1000"), objectMap(t, fields["limit"])["maximum"])
}

func TestHandoffScopeRequiresDocumentedASCIINames(t *testing.T) {
	backend := &inboxRecordingBackend{}
	server := NewServer(backend).WithDirectory(fleetOf("orders", "billing"))
	for _, args := range []string{
		`{"database":"orders","databa\u017fe":"billing"}`,
		`{"database":"orders","databa\u0073e":"billing"}`,
	} {
		got := callTool(server, restricted("orders"), toolGetInbox, args)
		if got.err == nil || got.err["reason"] != "invalid_arguments" {
			t.Errorf("lookalike or repeated target was not refused before binding")
		}
	}
	require.Zero(t, backend.calls)
}
