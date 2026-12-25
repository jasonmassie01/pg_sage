package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestStatusWaitDistinguishesImmediateReads(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"1", "60", "0", "-1", "61", "1.5", "null", `"1"`} {
		args := `{"handle":"plan:1","wait_seconds":` + value + `}`
		got := waitCall([]byte(toolCall(toolGetRequestStatus, args)))
		require.Equal(t, value == "1" || value == "60", got, value)
		require.False(t, waitCall([]byte(toolCall("get_status", args))))
	}
	for _, args := range []string{`{}`, `{"handle":"plan:1"}`,
		`{"handle":"plan:1","wait_seconds":1,"timeout_seconds":2}`} {
		require.False(t, waitCall([]byte(toolCall(toolGetRequestStatus, args))), args)
	}
	key := compactKeySchema(Tool{Name: toolGetRequestStatus})
	require.Contains(t, key.Description, "wait_seconds")
	require.Contains(t, key.Description, "60")
}

// Exercise a real HTTP write deadline. The fake event source holds the request open
// until the requested timeout. Concurrent wakeups are covered by wait_for_decision_test.
func TestStatusWaitSurvivesAnOrdinaryHTTPWriteDeadline(t *testing.T) {
	t.Parallel()
	backend, hub := newStatusBackend(), newFakeHub()
	backend.set("change_approval:7", ownedBy("a1", "pending", false))
	r := &Runtime{server: waitServer(backend, hub)}
	principal := agentPrincipalOf("a1")
	principal.Toolsets = []string{"core"}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.serveHTTP(w, q.WithContext(WithPrincipal(q.Context(), principal)))
	}))
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	defer srv.Close()
	args := `{"database":"orders","handle":"change_approval:7","wait_seconds":1}`
	client := srv.Client()
	client.Timeout = 6 * time.Second
	start := time.Now()
	res, err := client.Post(srv.URL, "application/json",
		strings.NewReader(toolCall(toolGetRequestStatus, args)))
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var response struct {
		Result struct {
			Content map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	require.NoError(t, json.NewDecoder(res.Body).Decode(&response))
	content := response.Result.Content
	require.Equal(t, "waiting", content["state"])
	require.Equal(t, "change_approval:7", content["handle"])
	require.Equal(t, "orders", content["database"])
	require.Equal(t, toolGetRequestStatus, objectMap(t, content["next"])["tool"])
	require.True(t, time.Since(start) >= 900*time.Millisecond)
	require.Equal(t, 0, hub.count())
}
