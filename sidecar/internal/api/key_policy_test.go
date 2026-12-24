package api

import (
	"fmt"
	"github.com/pg-sage/sidecar/internal/store"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecretWritesRefuseMissingKeysWithoutDetailLeak(t *testing.T) {
	for code, err := range map[string]error{"no_key": store.ErrNoKeyLocation, "key_missing": store.ErrKeyMissing} {
		w := httptest.NewRecorder()
		internalError(w, httptest.NewRequest("PUT", "/", nil), "write", fmt.Errorf("private: %w", err))
		body := w.Body.String()
		if w.Code != 409 || !strings.Contains(body, code) || strings.Contains(body, "private") {
			t.Fatalf("unexpected key error %d %s", w.Code, body)
		}
	}
}
