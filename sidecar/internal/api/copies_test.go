package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
)

func TestRetireCopyRequiresPersonAndExactScope(t *testing.T) {
	const ok = `{"kind":"standby","name":"east","addr":"local"}`
	for _, tc := range []struct {
		role, db, body string
		want           int
	}{
		{"viewer", "db", ok, 403}, {"operator", "db", ok, 403}, {"admin", "all", ok, 404},
		{"admin", "absent", ok, 404}, {"admin", "db", `{"kind":"standby","name":"east"}`, 400},
		{"admin", "db", ok + ok, 400}, {"admin", "db", `{"kind":"reader","name":"east","addr":"local","kind":"standby"}`, 400},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		r.SetPathValue("db", tc.db)
		ctx := context.WithValue(r.Context(), userContextKey, &auth.User{ID: 9, Role: tc.role})
		w := httptest.NewRecorder()
		retireCopyHandler(nil)(w, r.WithContext(ctx))
		if w.Code != tc.want {
			t.Errorf("%s %s %s: %d", tc.role, tc.db, tc.body, w.Code)
		}
	}
}
