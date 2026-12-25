package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
)

// Unit cases exercise the write boundary before runtime lookup. PostgreSQL
// CAS, concurrent writers and restart behavior are in executor/permission_db_test.
func TestPermissionRequestBoundary(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
		code string
	}{
		{"", 400, "invalid_request"},
		{"{}", 400, "invalid_request"},
		{`{"level":"watch","version":-1}`, 400, "invalid_request"},
		{`{"level":"auto","version":1}`, 400, "invalid_request"},
		{`{"level":"act","version":1}`, 400, "confirm_required"},
		{`{"level":"ask","version":1,"force":true}`, 400, "invalid_request"},
		{`{"level":"watch","version":9}{}`, 400, "invalid_request"},
		{`{"level":"ask","version":1}`, 503, "not_saved"},
	} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(tc.body))
		r.SetPathValue("db", "shop")
		ctx := context.WithValue(r.Context(), userContextKey, &auth.User{ID: 7, Role: "admin"})
		permissionHandler(nil)(rec, r.WithContext(ctx))
		if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.code) {
			t.Fatalf("body %q: %d %s", tc.body, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	permissionHandler(nil)(rec, httptest.NewRequest(http.MethodPut, "/", nil))
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "human_approval_required") {
		t.Fatalf("unauthenticated request %d %s", rec.Code, rec.Body)
	}
}
