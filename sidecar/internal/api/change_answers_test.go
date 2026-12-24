package api

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
)

// Stale or anonymous links cannot restore a suppressed question.
func TestAnswerInvalidTarget(t *testing.T) {
	for _, db := range []string{"", "all", "unknown"} {
		r := httptest.NewRequest("DELETE", "/?registration_key=old", nil)
		r.SetPathValue("db", db)
		r.SetPathValue("id", "123")
		ctx := context.WithValue(r.Context(), userContextKey, &auth.User{ID: 8, Role: "operator"})
		w := httptest.NewRecorder()
		changeAnswers(nil)(w, r.WithContext(ctx))
		if w.Code != 404 {
			t.Fatalf("db %q status %d", db, w.Code)
		}
	}
}
