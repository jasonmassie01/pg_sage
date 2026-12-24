package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// No external connection. Each pgx config must identify exactly the target
// the store and static fleet use before credentials can be tried.
func TestManagedPreviewPhysicalNames(t *testing.T) {
	for _, name := range []string{"all", ".", "..", "sales", "/sales", "//sales", "?db", "café"} {
		req := dbCreateRequest{Host: "::1", Username: "watch", DatabaseName: name}
		c, err := pgx.ParseConfig(buildManagedTestConnString(req, ""))
		if err != nil || c.Database != name || c.Host != req.Host || c.User != req.Username ||
			c.Port != 5432 || c.ConnectTimeout != 10*time.Second || c.TLSConfig == nil {
			t.Errorf("test connection changed the target or defaults for %q", name)
		}
	}
}

func TestManagedPreviewQuarantined(t *testing.T) {
	f := legacyAlias(t)
	for _, body := range []string{"", `{"host":"alias.invalid","database_name":".."}`} {
		req := httptest.NewRequest(http.MethodPost, f.path+"/test", strings.NewReader(body))
		req.Header.Set("X-Char-Role", "admin")
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		if w.Code != 409 || !strings.Contains(w.Body.String(), "alias") {
			t.Errorf("quarantined registration reached credential or preview handling: %d", w.Code)
		}
	}
	f.check(t, "all", true)
}
