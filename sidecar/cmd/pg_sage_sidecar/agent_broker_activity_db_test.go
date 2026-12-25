package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/agentguard/broker"
	"github.com/pg-sage/sidecar/internal/agentguard/envbind"
	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const activityBinding = "00000000-0000-4000-8000-0000000019aa"

type activityServer struct {
	pool   *pgxpool.Pool
	router http.Handler
	path   string
	who    string
	admin  int
	oncall int
}

type activityEnvelope struct {
	PrincipalID string            `json:"principal_id"`
	From        string            `json:"from"`
	To          string            `json:"to"`
	Items       []broker.Activity `json:"items"`
	Gaps        []api.ActivityGap `json:"gaps"`
}

func activityServerFixture(t *testing.T) activityServer {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "oncall_activity"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := func(role string) int {
		id, err := auth.CreateUser(ctx, pool, role+"@example.invalid", rand.Text(), role)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	admin := accounts(auth.RoleAdmin)
	oncall := accounts(auth.RoleOperator)
	store := agentguard.NewStore(pool)
	principal, err := store.Create(ctx, agentguard.CreateRequest{
		Name: "activity-demo", Profile: "readonly-analyst", EnvCeiling: agentguard.EnvDev,
		CreatedBy: "admin@example.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	return activityServer{pool: pool, who: principal.ID, admin: admin, oncall: oncall,
		path:   "/api/v1/agents/" + principal.ID + "/activity",
		router: activityRouter(t, pool, store)}
}

// Use a synthetic binding resolver. The session, operator role, SQL reads,
// activity handler, broker store and view of the audit are all real.
func activityRouter(t *testing.T, pool *pgxpool.Pool, store *agentguard.Store) http.Handler {
	t.Helper()
	prev, svc := fleetMgr, agentEnvSvc
	mgr, _ := managerWith(t, "orders", "offline", "new-db")
	fleetMgr = mgr
	resolve := func(_ context.Context, name string) (envbind.Database, error) {
		db := envbind.Database{Pool: pool, Name: name}
		switch name {
		case "orders":
			db.ID = activityBinding
		case "new-db":
		default:
			return db, envbind.ErrUnknownDatabase
		}
		return db, nil
	}
	agentEnvSvc = &envbind.Service{Resolve: resolve, Binder: envbind.NewBinder(nil, nil)}
	agentBrokerMu.Lock()
	original := agentBrokerState
	agentBrokerState = &agentBrokerRuntime{store: store}
	agentBrokerMu.Unlock()
	t.Cleanup(func() {
		agentBrokerMu.Lock()
		agentBrokerState, agentEnvSvc, fleetMgr = original, svc, prev
		agentBrokerMu.Unlock()
	})
	c := config.DefaultConfig()
	c.Mode, c.API.DatabaseGrants = "fleet", true
	rt := &api.RuntimeDeps{ConfigController: config.NewConfigController(c, nil),
		AgentActivity: agentActivityAPI{}}
	h, err := api.NewRouterFullRuntime(mgr, c, pool, nil, nil, nil, rt,
		api.SessionAuthMiddleware(pool))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (s activityServer) seed(t *testing.T) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	for i, task := range []string{"newer", "older", "private"} {
		pid := s.who
		if i == 2 {
			pid = "agp_zzzzzzzzzzzzzzzzzzzz"
		}
		when := now.Add(-time.Duration(i) * time.Microsecond)
		_, err := s.pool.Exec(context.Background(), `
			INSERT INTO sage.guard_query_audit
				(id, principal_id, database_id, at, task_id, verdict, reason, envelope_hash, classes)
			VALUES ($1, $2, $3::uuid, $4, $5, 'blocked', 'agent_classification', 'fixture', '{}')`,
			9007199254740993+i, pid, activityBinding, when, task)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (s activityServer) read(t *testing.T, query string) activityEnvelope {
	t.Helper()
	w := adminAPIRequest(t, s.router, s.pool, s.oncall, http.MethodGet, s.path+"?"+query, nil)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("unexpected response to %q: %d, cache=%q", query, w.Code,
			w.Header().Get("Cache-Control"))
	}
	var envelope activityEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.PrincipalID != s.who || len(envelope.Items) != 1 ||
		envelope.Items[0].Database != "orders" || envelope.Items[0].DatabaseID != activityBinding ||
		len(envelope.Items[0].Queries) != 1 || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("unexpected identity or page for %q: %+v", query, envelope)
	}
	return envelope
}

func TestAgentActivitySessionToPostgres(t *testing.T) {
	s := activityServerFixture(t)
	s.seed(t)
	page := s.read(t, "partial=1&limit=1")
	const cursor = "9007199254740993"
	if len(page.Gaps) != 2 || page.Gaps[0].Database != "new-db" ||
		page.Gaps[0].Reason != "unbound" || page.Gaps[1].Database != "offline" ||
		page.Gaps[1].Reason != "unavailable" || page.Items[0].NextCursor != cursor ||
		page.Items[0].Queries[0].TaskID != "newer" || page.Items[0].Queries[0].IDText != cursor {
		t.Fatalf("missing gaps or first task: %+v", page)
	}
	q := url.Values{"from": {page.From}, "to": {page.To},
		"database": {"orders"}, "cursor": {cursor}}
	last := s.read(t, q.Encode())
	if last.Items[0].NextCursor != "" || last.Items[0].Queries[0].TaskID != "older" ||
		last.Items[0].Queries[0].IDText != "9007199254740994" {
		t.Fatalf("last page: %+v", last)
	}
	store := auth.NewDatabaseGrantStore(s.pool)
	_, err := store.SetGrant(context.Background(), auth.GrantChange{ActorID: s.admin,
		UserID: s.oncall, Database: "orders", Role: auth.RoleOperator, SourceIP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"partial=1", q.Encode()} {
		w := adminAPIRequest(t, s.router, s.pool, s.oncall, "GET", s.path+"?"+query, nil)
		if w.Code != 403 || strings.Contains(w.Body.String(), "newer") ||
			strings.Contains(w.Body.String(), "older") {
			t.Fatalf("scoped caller read fleet data, status %d", w.Code)
		}
	}
}
