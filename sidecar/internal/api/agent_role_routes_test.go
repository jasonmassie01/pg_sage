package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Session identity must be present independently of any client-supplied fields.
// No shared state. Role transactions and races use agentguard's cluster fixtures.
func TestAgentRoleRequestMustBindReviewer(t *testing.T) {
	for _, body := range []string{
		"{}", "null", "{",
		`{"database":"all","decision":"review"}`,
		`{"database":"shop","decision":"apply","user":3}`,
		`{"database":"shop","decision":"apply","revision":"old"}`,
		`{"database":"shop","decision":"review"}`,
	} {
		t.Run(body, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			request.SetPathValue("id", "agp_aaaaaaaaaaaaaaaaaaaa")
			resp := httptest.NewRecorder()
			roleHandler(func(context.Context, AgentRoleInput) (AgentRoleReply, error) {
				t.Fatal("accepted unauthenticated request")
				return AgentRoleReply{}, nil
			}).ServeHTTP(resp, request)
			if resp.Code < 400 || resp.Code >= 500 || resp.Body.Len() == 0 {
				t.Fatalf("got %d %q", resp.Code, resp.Body.String())
			}
		})
	}
}
