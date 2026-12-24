package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

const releaseReviewPath = "/api/v1/agents/kill/release"
const principalReviewPath = "/api/v1/agents/" + killTestPID + "/unfreeze"

// Handler tests use a recording switch. Real votes, changed registrations,
// authority and lock waits are covered by the database tests.
func TestAgentKillRoutes_ReviewRequiredBeforeDelegation(t *testing.T) {
	sw := &fakeKillSwitch{}
	mux := newKillAPI(sw)
	admin := adminNamed("reviewer@example.invalid")
	for _, path := range []string{releaseReviewPath, principalReviewPath} {
		body := map[string]any{"reason": "confirm"}
		if path == releaseReviewPath {
			body["scope"] = "all"
		}
		for _, key := range []any{"omit", nil, "", 1, false, []string{"x"}, strings.Repeat("A", 64),
			strings.Repeat("0", 63), strings.Repeat("a", 65), strings.Repeat("h", 64)} {
			if key != "omit" {
				body["review_key"] = key
			}
			code, out := doJSON(t, mux, admin, http.MethodPost, path, body)
			require.Equal(t, http.StatusConflict, code)
			require.Equal(t, "review_changed", out["code"])
			require.Contains(t, out["error"], "Refresh")
		}
	}
	require.Empty(t, sw.releases)
	require.Empty(t, sw.unfreezes)
}

func TestAgentKillRoutes_ReviewRejectsAmbiguousInput(t *testing.T) {
	sw := &fakeKillSwitch{}
	mux := newKillAPI(sw)
	admin := adminNamed("reviewer@example.invalid")
	key := strings.Repeat("a", 64)
	body := `{"reason":"confirmed","review_key":"` + key + `"`
	for _, raw := range []string{body + `,"review_key":"` + key + `"}`,
		body + `,"REVIEW_KEY":"` + key + `"}`, body + `}{}`, body + `,"reason":"changed"}`,
		body + `,"unexpected":1}`, body + `,"who":"` + strings.Repeat("w", maxAgentKillBody) + `"}`} {
		req := httptest.NewRequest(http.MethodPost, principalReviewPath, strings.NewReader(raw))
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, withUser(req, admin))
		require.Equal(t, http.StatusUnprocessableEntity, out.Code)
		require.Contains(t, out.Body.String(), "invalid_arguments")
	}
	require.Empty(t, sw.unfreezes)
}

func (f *fakeKillSwitch) OpenFreeze(ctx context.Context, scope, target string) (
	agentguard.FreezeList, error) {
	list, err := f.OpenFreezes(ctx)
	if err != nil {
		return agentguard.FreezeList{}, err
	}
	for _, row := range list.Items {
		if row.Scope == scope && row.Target == target {
			return agentguard.FreezeList{Items: []agentguard.ListedFreeze{row}}, nil
		}
	}
	return agentguard.FreezeList{}, nil
}
