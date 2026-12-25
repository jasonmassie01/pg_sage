package api

import (
	"errors"
	"net/http"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// The route must warn about partial work while keeping the underlying database
// diagnostic out of the HTTP body. The DB probes check the actual compensation.
// No concurrent access test here. The handler serializes one immutable receipt.
func TestAgentKillRoutes_UnresolvedReleaseNamesTheReviewAndRecovery(t *testing.T) {
	for _, contained := range []bool{false, true} {
		sw := &fakeKillSwitch{err: errors.New("internal test diagnostic"),
			unfreeze: agentguard.UnfreezeResult{RequestID: 41, Unresolved: true, Recontained: contained,
				Clusters: []agentguard.UnfreezeCluster{{ClusterKey: "private", ActionID: 18, Rotated: true}}}}
		code, body := doJSON(t, newKillAPI(sw), adminNamed("a@example.com"), "POST",
			principalReviewPath, map[string]any{"reason": "reviewed", "review_key": fixtureReviewKey})
		require.Equal(t, http.StatusConflict, code)
		require.Equal(t, "unfreeze_unresolved", body["code"])
		require.Equal(t, true, body["unresolved"])
		require.Equal(t, false, body["applied"])
		require.Equal(t, false, body["pending"])
		require.Equal(t, contained, body["recontained"])
		require.Equal(t, float64(41), body["request_id"])
		require.Equal(t, float64(1), body["affected_clusters"])
		require.Contains(t, body["error"], "review")
		require.NotContains(t, body["error"], "internal test diagnostic")
		require.NotContains(t, body["error"], "private")
	}
}
