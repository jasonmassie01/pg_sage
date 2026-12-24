package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/permission"
)

func TestPermissionReadbackAndRegistration(t *testing.T) {
	f := newCardFixture(t)
	db := f.table
	ctx := context.WithValue(t.Context(), userContextKey, &auth.User{ID: 7, Role: "admin"})
	s := permission.NewStore(f.pool, f.pool, db, "")
	if err := s.Initialize(ctx, permission.Legacy{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM sage.permission WHERE database_name=$1", db); err != nil {
			t.Error(err)
		}
	})
	f.exec.WithPermission(s)
	f.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: db, Pool: f.pool, Executor: f.exec,
		Status: &fleet.InstanceStatus{}})
	call := func(method, body string, want int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, "/", strings.NewReader(body))
		req.SetPathValue("db", db)
		rec := httptest.NewRecorder()
		permissionHandler(f.mgr)(rec, req.WithContext(ctx))
		var obj map[string]any
		if rec.Code != want || json.Unmarshal(rec.Body.Bytes(), &obj) != nil {
			t.Fatalf("request returned %d %s", rec.Code, rec.Body)
		}
		return obj
	}
	first := call("GET", "", 200)
	shown := func() string { return f.mgr.GetInstance(db).SnapshotStatus().TrustLevel }
	if shown() != "observation" {
		t.Fatalf("Watch shown as %q", shown())
	}
	key, _ := first["registration_key"].(string)
	if first["level"] != "watch" || key == "" {
		t.Fatalf("missing binding %+v", first)
	}
	body := fmt.Sprintf(`{"level":"ask","version":1,"registration_key":%q}`, key)
	call("PUT", strings.Replace(body, key, "old", 1), 409)
	saved := call("PUT", body, 200)
	if shown() != "advisory" || f.exec.CurrentTrust(ctx) != shown() {
		t.Fatalf("Ask approval controls and executor disagree: %q", shown())
	}
	call("PUT", body, 409)
	got := call("GET", "", 200)
	if saved["version"] != float64(2) || got["level"] != "ask" || got["database"] != db {
		t.Fatalf("readback %+v", got)
	}
	select {
	case <-f.exec.ReviewRequests():
	default:
		t.Fatal("saving Ask did not wake background review")
	}
}
