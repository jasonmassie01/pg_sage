package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

const detailScopeID = "9007199254740993"
const detailScopeURL = "/api/v1/actions/" + detailScopeID
const detailScopeTime = "2026-12-20T05:20:00.123456Z"

func addScopedAction(t *testing.T, name, reversal string) *pgxpool.Pool {
	t.Helper()
	p := planDB(t, name)
	_, err := p.Exec(t.Context(), `INSERT INTO sage.action_log
	 (id, action_type, sql_executed, rollback_sql, outcome, executed_at)
	 OVERRIDING SYSTEM VALUE VALUES
	 (9007199254740993, 'create_index', 'SELECT 1', $1, 'success',
	  '2026-12-20 11:05:00.123456+05:45'::timestamptz)`, reversal)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func scopedDetailMux(mgr *fleet.DatabaseManager) http.Handler {
	src := &dbAuthzSource{}
	src.set(2, map[string]string{"orders": auth.RoleViewer})
	m := http.NewServeMux()
	registerObservabilityRoutes(m, mgr, nil)
	return withDatabaseAuthz(&databaseAuthz{grants: src}, m)
}

func TestActionDetailScopePreservesAuthorizedExecution(t *testing.T) {
	m := fleet.NewManager(config.DefaultConfig())
	for _, name := range []string{"orders", "other"} {
		p := addScopedAction(t, name, "UNDO "+name)
		m.RegisterInstance(&fleet.DatabaseInstance{Name: name, Pool: p})
	}
	h := scopedDetailMux(m)
	for _, test := range []struct {
		u            *auth.User
		suffix, name string
	}{
		{testAdminUser(), "?database=other", "other"},
		{dbOperator(2), "?database=orders", "orders"},
		{dbOperator(2), "", "orders"},
		{dbOperator(2), "?database=all", "orders"},
	} {
		r := withUser(httptest.NewRequest(http.MethodGet, detailScopeURL+test.suffix, nil), test.u)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Error("authorized action details may be reused after the caller or database changes")
		}
		code, a, _ := inboxGet(t, h, detailScopeURL+test.suffix, test.u)
		at, _ := a["executed_at"].(string)
		instant, err := time.Parse(time.RFC3339Nano, at)
		if code != 200 || a["id"] != detailScopeID || a["ledger_key"] != "log:"+detailScopeID ||
			a["database_name"] != test.name || a["record_kind"] != "executed" ||
			a["executed_at_utc"] != detailScopeTime || a["rollback_sql"] != "UNDO "+test.name ||
			err != nil || instant.UTC().Format(time.RFC3339Nano) != detailScopeTime {
			t.Errorf("wrong execution identity for %s, status %d", test.name, code)
		}
	}
}

func TestActionDetailScopeRejectsWrongOrAmbiguousTargets(t *testing.T) {
	m := fleet.NewManager(config.DefaultConfig())
	for _, name := range []string{"orders", "other"} {
		m.RegisterInstance(&fleet.DatabaseInstance{Name: name, Pool: addScopedAction(t, name, "PRIVATE")})
	}
	h := scopedDetailMux(m)
	for _, test := range []struct {
		u      *auth.User
		suffix string
		code   int
	}{
		{testAdminUser(), "", 400},
		{testAdminUser(), "?database=all", 400},
		{testAdminUser(), "?database=orders&database=other", 400},
		{testAdminUser(), "?database=orders&database=orders", 400},
		{dbOperator(2), "?database=other", 404},
		{testViewerUser(), "?database=missing", 404},
	} {
		code, row, body := inboxGet(t, h, detailScopeURL+test.suffix, test.u)
		if code != test.code || row["database_name"] != nil || strings.Contains(body, "PRIVATE") {
			t.Fatalf("selection %s returned %d", test.suffix, code)
		}
	}
}

type detailReplacement struct {
	once sync.Once
	swap func()
}

type detailReadStarted struct{}

func (d *detailReplacement) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, actionDetailFrom) {
		return context.WithValue(ctx, detailReadStarted{}, true)
	}
	return ctx
}

func (d *detailReplacement) TraceQueryEnd(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryEndData) {
	if data.Err == nil && ctx.Value(detailReadStarted{}) == true {
		d.once.Do(d.swap)
	}
}

// Replace the registered instance after PostgreSQL returned a valid record
// but before the HTTP response. The scoped read view still holds the old pointer.
func TestActionDetailScopeClosesOnConcurrentReplacement(t *testing.T) {
	m := fleet.NewManager(config.DefaultConfig())
	old := addScopedAction(t, "before", "PRIVATE")
	next := &fleet.DatabaseInstance{Name: "orders", Pool: addScopedAction(t, "after", "UNDO after")}
	cfg := old.Config()
	cfg.ConnConfig.Tracer = &detailReplacement{swap: func() { m.RegisterInstance(next) }}
	p, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	m.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: p})
	h := scopedDetailMux(m)
	path := detailScopeURL + "?database=orders"
	code, row, body := inboxGet(t, h, path, dbOperator(2))
	if m.GetInstance("orders") != next || code != 404 || strings.Contains(body, "PRIVATE") ||
		row["rollback_sql"] != nil {
		t.Fatalf("stale scoped view returned data, status %d", code)
	}
	code, row, _ = inboxGet(t, h, path, dbOperator(2))
	if code != 200 || row["database_name"] != "orders" || row["rollback_sql"] != "UNDO after" {
		t.Fatalf("fresh request missed current action, status %d", code)
	}
}
