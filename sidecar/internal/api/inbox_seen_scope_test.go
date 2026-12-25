package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

const (
	visitTime = "2026-11-16T09:00:00.123456Z"
	visitDB   = "orders-west.2"
	visitPath = "?database=" + visitDB
)

type visitFixture struct {
	pool *pgxpool.Pool
	mgr  *fleet.DatabaseManager
	h    http.Handler
	user *auth.User
}

// The control database can also be a monitored member in YAML fleets.
func visitSetup(t *testing.T, standalone bool) visitFixture {
	t.Helper()
	pool := planDB(t, "scoped_visit")
	cfg := config.DefaultConfig()
	cfg.Mode, cfg.API.DatabaseGrants = "fleet", true
	if standalone {
		cfg.Mode = "standalone"
	}
	f := visitFixture{pool: pool, mgr: fleet.NewManager(cfg)}
	f.user = f.actor(t, "first@example.invalid")
	f.register(t, visitDB, pool, standalone)
	f.h = newTestRouter(f.mgr, cfg, pool, nil, nil, nil, nil)
	return f
}

func (f visitFixture) actor(t *testing.T, email string) *auth.User {
	t.Helper()
	u := &auth.User{ID: inboxSeenUser(t, f.pool, email), Email: email, Role: auth.RoleViewer}
	err := f.pool.QueryRow(t.Context(), "SELECT created_at FROM sage.users WHERE id=$1",
		u.ID).Scan(&u.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (f visitFixture) register(t *testing.T, name string, pool *pgxpool.Pool, standalone bool) {
	t.Helper()
	c := pool.Config().ConnConfig
	cfg := config.DatabaseConfig{Name: name, Host: c.Host, Port: int(c.Port), Database: c.Database,
		User: c.User, Provider: "self-managed", Password: "PRIVATE_NEVER_RETURN"}
	var id int
	if !standalone {
		err := f.pool.QueryRow(t.Context(), `INSERT INTO sage.databases
			(name,host,port,database_name,username,password_enc)
			VALUES($1,$2,$3,$4,$5,'x') RETURNING id`,
			name, cfg.Host, cfg.Port, cfg.Database, cfg.User).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
	}
	f.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: name, DatabaseID: id, Pool: pool,
		Config: cfg, Status: &fleet.InstanceStatus{
			Connected: true, DatabaseName: name, Platform: cfg.Provider}})
}

func visitRequest(h http.Handler, user *auth.User, method, query, body, typ string) (
	*httptest.ResponseRecorder, map[string]any) {
	req := httptest.NewRequest(method, inboxSeenPath+query, strings.NewReader(body))
	if user != nil {
		req = withUser(req, user)
	}
	if typ != "" {
		req.Header.Set("Content-Type", typ)
	}
	out := httptest.NewRecorder()
	h.ServeHTTP(out, req)
	var data map[string]any
	if err := json.Unmarshal(out.Body.Bytes(), &data); err != nil {
		return out, nil
	}
	return out, data
}

func (f visitFixture) call(t *testing.T, query, body string, code int) map[string]any {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	w, data := visitRequest(f.h, f.user, method, query, body, "application/json")
	if w.Code != code || data == nil {
		t.Fatalf("%s %q got status %d, want %d and JSON", method, query, w.Code, code)
	}
	for _, bad := range []string{"PRIVATE", "127.0.0.1", "postgres", "@example.", "password"} {
		if strings.Contains(w.Body.String(), bad) {
			t.Error("response disclosed a private value")
		}
	}
	return data
}

func (f visitFixture) read(t *testing.T, name string, expected any) string {
	t.Helper()
	w, got := visitRequest(f.h, f.user, "GET", "?database="+name, "", "")
	id, _ := got["scope_id"].(string)
	seen, present := got["seen_at"]
	if w.Code != 200 || !present || len(got) != 3 || got["database"] != name ||
		!regexp.MustCompile("^[0-9a-f]{64}$").MatchString(id) || seen != expected ||
		w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("scope %q status %d, got %v, wanted visit %v", name, w.Code, got, expected)
	}
	return id
}

func visitMark(scope, at string) string {
	return `{"seen_at":"` + at + `","scope_id":"` + scope + `"}`
}

func (f visitFixture) global(t *testing.T, want any) {
	t.Helper()
	body := f.call(t, "", "", 200)
	if v, ok := body["seen_at"]; !ok || v != want || len(body) != 1 {
		t.Fatalf("fleet cursor %v, want %v", body, want)
	}
}

func TestInboxSeenScopeNoSilentFallback(t *testing.T) {
	store := &fakeInboxSeen{}
	h := inboxSeenMux(store)
	valid := visitMark(strings.Repeat("a", 64), visitTime)
	for _, q := range []string{visitPath, "", "?database=", "?database=all", "?database",
		"?db=orders", "?database=A&database=B", "?database=A&other=B", "?d%zz=A",
		"?database=%zz", "?database=%ff", "?database=a;b", "?database=*", "?database=..%2Fa"} {
		for _, method := range []string{"GET", "POST"} {
			if method == "GET" && q == "" {
				continue
			}
			w, data := visitRequest(h, seenViewer, method, q, valid, "application/json")
			if w.Code < 400 || data["error"] == nil || len(store.marks) > 0 {
				t.Fatalf("unsupported %s scope %q fell through to fleet status %d", method, q, w.Code)
			}
		}
	}
	for _, field := range []string{"scope_id", "Scope_ID", "database"} {
		w, _ := visitRequest(h, seenViewer, "POST", "", `{"`+field+`":"a"}`, "application/json")
		if w.Code != 400 || len(store.marks) != 0 {
			t.Fatalf("missing query silently marked fleet with %q", field)
		}
	}
}

func TestInboxSeenScopeFleetAndPeopleStaySeparate(t *testing.T) {
	f := visitSetup(t, false)
	other := planDB(t, "another_member")
	f.register(t, "audit", other, false)
	// Neither operation may query the monitored member.
	reads := other.Stat().AcquireCount()
	f.call(t, "", `{"seen_at":"2026-11-17T09:00:00Z"}`, 200)
	id := f.read(t, visitDB, nil)
	second := f.read(t, "audit", nil)
	if id == second {
		t.Fatal("different registrations shared a scope")
	}
	got := f.call(t, "?database=orders%2Dwest.2", visitMark(id, visitTime), 200)
	if got["scope_id"] != id || got["database"] != visitDB || got["seen_at"] != visitTime ||
		len(got) != 3 {
		t.Fatalf("missing exact mark %v", got)
	}
	f.call(t, "?database=audit", visitMark(id, visitTime), 409)
	f.read(t, "audit", nil)
	g := f
	g.user = g.actor(t, "second@example.invalid")
	if g.read(t, visitDB, nil) == id {
		t.Fatal("scope was transferable to another user")
	}
	g.call(t, visitPath, visitMark(id, visitTime), 409)
	g.global(t, nil)
	f.global(t, "2026-11-17T09:00:00Z")
	if f.read(t, visitDB, visitTime) != id {
		t.Fatal("unchanged registration lost its scope")
	}
	if other.Stat().AcquireCount() != reads {
		t.Error("member pool queried during a control-only read")
	}
}

func TestInboxSeenScopeRejectsInvalidBody(t *testing.T) {
	f := visitSetup(t, false)
	id := f.read(t, visitDB, nil)
	valid := visitMark(id, visitTime)
	for _, body := range []string{"", "{}", "null", "[]", valid + "{}", valid + "]",
		`{"seen_at":"` + visitTime + `"}`, `{"scope_id":"` + id + `"}`,
		visitMark("", visitTime), visitMark(strings.ToUpper(id), visitTime),
		visitMark(id, "bad"), visitMark(id, "2099-01-01T00:00:00Z"),
		visitMark(id, "0001-01-01T00:00:00Z"), visitMark(id, visitTime+"junk"),
		`{"seen_at":0,"scope_id":"` + id + `"}`, `{"seen_at":null,"scope_id":"` + id + `"}`,
		`{"database":"audit",` + valid[1:], `{"user_id":2,` + valid[1:],
		`{"scope_id":"` + id + `",` + valid[1:], `{"seen_at":"` + visitTime + `",` + valid[1:],
		strings.Repeat(" ", 4096) + valid} {
		w, got := visitRequest(f.h, f.user, "POST", visitPath, body, "application/json")
		if w.Code != 400 || got["error"] == nil {
			t.Fatalf("invalid scoped body got %d", w.Code)
		}
	}
	for _, typ := range []string{"", "text/plain", "application/jsonx"} {
		w, _ := visitRequest(f.h, f.user, "POST", visitPath, valid, typ)
		if w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("wrong type %q got %d", typ, w.Code)
		}
	}
	f.read(t, visitDB, nil)
	f.global(t, nil)
}

func TestInboxSeenScopeStandaloneRestartAndPrecision(t *testing.T) {
	f := visitSetup(t, true)
	id := f.read(t, visitDB, nil)
	for _, at := range []string{"2026-11-16T14:30:00.123456789+05:30", visitTime,
		"2026-11-16T08:59:59Z"} {
		if got := f.call(t, visitPath, visitMark(id, at), 200); got["seen_at"] != visitTime {
			t.Fatalf("lossy or regressing time %v", got)
		}
	}
	cfg := f.mgr.Config()
	f.mgr = fleet.NewManager(cfg)
	f.register(t, visitDB, f.pool, true)
	f.h = newTestRouter(f.mgr, cfg, f.pool, nil, nil, nil, nil)
	next := f.read(t, visitDB, visitTime)
	if next == id {
		t.Fatal("new runtime accepted a prior tab")
	}
	f.call(t, visitPath, visitMark(id, visitTime), 409)
	f.call(t, visitPath, visitMark(next, visitTime), 200)
	f.global(t, nil)
	f.assertSlots(t, 1)
}

func (f visitFixture) assertSlots(t *testing.T, want int) {
	t.Helper()
	var n int
	err := f.pool.QueryRow(t.Context(), "SELECT count(*) FROM sage.inbox_database_seen").Scan(&n)
	if err != nil || n != want {
		t.Fatalf("retained %d visit rows, want %d, error %v", n, want, err)
	}
}
