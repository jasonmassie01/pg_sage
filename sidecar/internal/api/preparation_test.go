package api

import (
	"context"
	"encoding/json"
	"github.com/pg-sage/sidecar/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreateManagedDatabaseReturnsPreparation(t *testing.T) {
	deps := &DatabaseDeps{PrepareInBackground: true,
		ApplyCreate: func(_ context.Context, in store.DatabaseInput, creator int) (
			*store.DatabaseRecord, error) {
			if in.Name != "shop" {
				t.Fatalf("wrong database %s", in.Name)
			}
			return &store.DatabaseRecord{ID: 4, Name: in.Name}, nil
		}}
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"shop","password":"never echoed"}`))
	w := httptest.NewRecorder()
	createManagedDBHandler(deps)(w, r)
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusAccepted ||
		result["phase"] != "preparing" || result["name"] != "shop" ||
		strings.Contains(w.Body.String(), "never echoed") {
		t.Fatalf("response %d %s", w.Code, w.Body.String())
	}
}
func TestManagedConnectionErrorsHaveSafeReasons(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{ErrDatabasePassword, "password_refused"}, {ErrDatabaseConnection, "connection_failed"},
	} {
		w := httptest.NewRecorder()
		if !writeDatabaseInputError(w, tc.err) || w.Code != 422 ||
			!strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
}
