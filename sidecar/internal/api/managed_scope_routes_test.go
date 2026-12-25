package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// No store needed. Exercise production registration and anonymous gate dispatch.
func TestManagedAndScopedDatabaseRoutesCoexist(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	cfg := &config.Config{}
	registerSRERoutes(mux, nil, cfg, nil, RuntimeDeps{})
	registerOnboardingRoutes(mux, nil, cfg, nil, nil)
	registerDatabaseRoutes(mux, &DatabaseDeps{})
	const base = "/api/v1/databases/"
	for _, tc := range []struct{ method, path, pattern string }{
		{"GET", "managed/1", "managed/{id}"},
		{"PUT", "managed/1", "managed/{id}"},
		{"GET", "shop/permission", "{db}/permission"},
		{"PUT", "shop/permission", "{db}/permission"},
		{"GET", "shop/answers", "{db}/answers"},
		{"DELETE", "shop/answers/8", "{db}/answers/{id}"},
		{"PUT", "shop/disk-size", "{db}/disk-size"},
		{"GET", "shop/backup", "{db}/backup"},
		{"PUT", "shop/backup", "{db}/backup"},
	} {
		r := httptest.NewRequest(tc.method, base+tc.path, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if r.Pattern != tc.method+" "+base+tc.pattern || (w.Code != 401 && w.Code != 403) {
			t.Errorf("%s %s matched %q returning %d", tc.method, tc.path, r.Pattern, w.Code)
		}
	}
}
