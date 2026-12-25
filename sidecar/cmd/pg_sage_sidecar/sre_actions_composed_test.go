package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
	"github.com/pg-sage/sidecar/internal/mcptoken"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/sre"
	sreaction "github.com/pg-sage/sidecar/internal/sre/action"
	"github.com/pg-sage/sidecar/internal/sre/probes"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Sage SRE M5 composed: CHECK-39 on the real mounted router with real
// MCP tokens (MCP over HTTP is token-only) and the production MCP backend. sre_request_execution creates
// exactly one approval item in the database's existing queue, executes
// nothing (the blocking statement keeps running), and both action tools
// refuse a viewer.

type m5Chain struct {
	holderPID int
	done      chan error
}

// startM5ActiveChain runs a long writer with two other writers queued behind it.
func startM5ActiveChain(t *testing.T, ctx context.Context, dsn string,
	pool *pgxpool.Pool) *m5Chain {
	t.Helper()
	table := fmt.Sprintf("sre_m5_mcp_%d", time.Now().UnixNano())
	ident := pgx.Identifier{table}.Sanitize()
	if _, err := pool.Exec(ctx, "CREATE TABLE "+ident+" (id int); INSERT INTO "+ident+
		" VALUES (1)"); err != nil {
		t.Fatalf("chain table: %v", err)
	}
	var conns []*pgx.Conn
	dial := func() *pgx.Conn {
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		conns = append(conns, c)
		return c
	}
	ch := &m5Chain{done: make(chan error, 1)}
	var wg sync.WaitGroup
	ch.cleanupAtEnd(t, pool, &wg, &conns, ident)
	ch.startHolder(t, ctx, dial(), pool, &wg, ident)
	for i, sql := range []string{"UPDATE " + ident + " SET id=3",
		"UPDATE " + ident + " SET id=4"} {
		c := dial()
		wg.Go(func() {
			if _, err := c.Exec(context.Background(), sql); err != nil {
				t.Errorf("queued operation: %v", err)
			}
		})
		waitComposedWaiters(t, ctx, pool, i+1)
	}
	// The service requires a 60 s transaction age for a hot-row cancel.
	time.Sleep(60 * time.Second)
	return ch
}

func (ch *m5Chain) startHolder(t *testing.T, ctx context.Context, holder *pgx.Conn,
	pool *pgxpool.Pool, wg *sync.WaitGroup, ident string) {
	t.Helper()
	ch.holderPID = int(holder.PgConn().PID())
	// Keep the blocker alive for the fixture lifetime. A fixed sleep could expire
	// naturally during authenticated status reads under the race detector.
	lifetime := 24 * time.Hour
	if deadline, ok := t.Deadline(); ok {
		lifetime = time.Until(deadline)
	}
	wg.Go(func() {
		_, err := holder.Exec(ctx, "UPDATE "+ident+" SET id=2 RETURNING pg_sleep($1)",
			lifetime.Seconds())
		ch.done <- err
	})
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		var ready bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE pid = $1 AND state = 'active' AND wait_event = 'PgSleep'
		)`, ch.holderPID).Scan(&ready)
		if err != nil {
			t.Fatalf("check live holder: %v", err)
		}
		if ready {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("holder never entered pg_sleep")
}

func (ch *m5Chain) cleanupAtEnd(t *testing.T, pool *pgxpool.Pool, wg *sync.WaitGroup,
	conns *[]*pgx.Conn, ident string) {
	t.Helper()
	t.Cleanup(func() {
		bg := context.Background()
		if ch.holderPID != 0 {
			if _, err := pool.Exec(bg, "SELECT pg_cancel_backend($1)", ch.holderPID); err != nil {
				t.Errorf("cancel test holder: %v", err)
			}
		}
		wg.Wait()
		for _, c := range *conns {
			if err := c.Close(bg); err != nil {
				t.Errorf("close test session: %v", err)
			}
		}
		if _, err := pool.Exec(bg, "DROP TABLE IF EXISTS "+ident); err != nil {
			t.Errorf("drop chain table: %v", err)
		}
	})
}

type m5Fixture struct {
	pool     *pgxpool.Pool
	inv      sre.Investigation
	actions  *sreaction.ActionService
	router   http.Handler
	operator string
	viewer   string
	chain    *m5Chain
}

// The MCP router receives its config and manager directly. The two live
// request tests must not overwrite daemon state or share their queue.
func newM5Fixture(t *testing.T, label string) *m5Fixture {
	t.Helper()
	dsn := testdb.CreateDatabase(t, label)
	ctx := t.Context()
	c := composedConfig("standalone")
	c.MCP.Enabled, c.MCP.Transport = true, "http"
	pool := openComposedPool(t, ctx, dsn)
	f := &m5Fixture{pool: pool, chain: startM5ActiveChain(t, ctx, dsn, pool)}
	svc, err := newSREInvestigator(sreInvestigatorDeps{control: pool, monitored: pool,
		runner: probes.NewRunner(pool, probes.Catalog(), probes.NewLimiter(1)),
		name:   "m5_db", runtimeKey: fmt.Sprintf("m5:%d", time.Now().UnixNano()),
		settings: c.SRE, logFn: func(string, string, ...any) {}})
	if err != nil {
		t.Fatalf("investigator: %v", err)
	}
	inv, _, err := svc.Coordinator().Start(ctx, sre.Trigger{CaseID: "case:m5",
		Kind: sre.TriggerLock, Subject: "incident m5", IdempotencyKey: "m5:lock"})
	if err != nil || svc.Coordinator().Investigate(ctx, inv.ID) != nil {
		t.Fatalf("investigation: %v", err)
	}
	f.inv = inv
	execCfg := config.DefaultConfig()
	execCfg.Trust.Level = "advisory"
	exec := executor.New(pool, execCfg, time.Time{}, func(string, string, ...any) {})
	exec.EnableStandingPolicyDocument(policy.StaffedProfile(), nil)
	exec.WithEmergencyStopCheck(func(context.Context) bool { return false })
	settings := c.SRE.Actions
	settings.RequestApproval = false
	if f.actions, err = newSREActions(sreActionDeps{service: svc, monitored: pool,
		executor: exec, name: "m5_db", settings: settings,
		logFn: func(string, string, ...any) {}}); err != nil {
		t.Fatalf("actions: %v", err)
	}
	mgr := fleet.NewManager(c)
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "m5_db", Pool: pool,
		Executor: exec, Status: &fleet.InstanceStatus{}, Investigations: svc,
		Actions: f.actions})
	f.router = m5Router(t, c, mgr, pool)
	f.operator = m5Token(t, pool, mcpScopes(true))
	f.viewer = m5Token(t, pool, mcpScopes(false))
	return f
}

// m5Router mounts the production MCP backend on the real router behind
// real session authentication.
func m5Router(t *testing.T, c *config.Config, mgr *fleet.DatabaseManager,
	pool *pgxpool.Pool) http.Handler {
	t.Helper()
	access := &fleetMCPAccess{manager: mgr, fallback: pool}
	gate := &fleetStandingPolicyGate{manager: mgr}
	backend, err := mcp.NewProductionBackend(mcp.ProductionDependencies{
		Gate: gate, Planner: mcp.DeterministicIntentPlanner{},
		Executor: &fleetIntentExecutor{access: access, gate: gate, cloneConfig: c.Clone,
			migrationFactory: configuredMCPMigrationRuntime},
		Policy: access, Ledger: access, Value: access, Guarantees: access,
		Investigations: access, Actions: access,
		RequestStatus: mcp.NewRequestStatusReader(fleetStatusPools(mgr)),
	})
	if err != nil {
		t.Fatalf("backend: %v", err)
	}
	runtime, err := mcp.NewRuntime(c.MCP, mcp.NewServer(backend), nil, nil)
	if err != nil {
		t.Fatalf("runtime: %v", err)
	}
	router, err := api.NewRouterFullRuntime(mgr, c, pool, nil, nil, nil,
		&api.RuntimeDeps{
			MCPHandler:       runtime.HTTPHandler(),
			ConfigController: config.NewConfigController(c, nil),
		}, api.SessionAuthMiddleware(pool))
	if err != nil {
		t.Fatalf("router: %v", err)
	}
	return router
}

// m5Token is a person's MCP token: every scope for an operator, read
// only for a viewer.
func m5Token(t *testing.T, pool *pgxpool.Pool, scopes []string) string {
	t.Helper()
	return m5ScopedToken(t, pool, scopes, []string{"core", "incidents"})
}

func m5ScopedToken(t *testing.T, pool *pgxpool.Pool, scopes, sets []string) string {
	t.Helper()
	ctx := context.Background()
	id, err := auth.CreateUser(ctx, pool, fmt.Sprintf("m5-%d@test.local",
		time.Now().UnixNano()), "correct horse battery", auth.RoleOperator)
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	tok, err := mcptoken.NewStore(pool).Create(ctx, mcptoken.CreateRequest{
		Name: fmt.Sprintf("m5-%d", time.Now().UnixNano()), Kind: mcptoken.KindOperator,
		Scopes: scopes, Toolsets: sets, Databases: []string{"*"}, ExpiresIn: time.Hour,
		OwnerUserID: id, CreatedBy: "m5@test.local"})
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	return tok.Secret
}

func mcpScopes(operator bool) []string {
	if operator {
		return []string{"read", "propose", "approve"}
	}
	return []string{"read"}
}

// mcpTool calls one tool with an MCP token; it returns the HTTP status, the
// structured content and the JSON-RPC error.
func (f *m5Fixture) mcpTool(t *testing.T, token, tool string,
	args map[string]any) (int, map[string]any, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1,
		"method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	var resp struct {
		Result map[string]any `json:"result"`
		Error  map[string]any `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	content, _ := resp.Result["structuredContent"].(map[string]any)
	if resp.Result["isError"] == true { // a tool execution error (MCP 2025-06-18+)
		failure, _ := content["error"].(map[string]any)
		return w.Code, nil, failure
	}
	return w.Code, content, resp.Error
}

func (f *m5Fixture) queueRows(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM sage.action_queue
		WHERE identity_key LIKE 'sre_proposal:%' AND finding_id IN (SELECT id
		FROM sage.findings WHERE detail->>'investigation_id' = $1)`,
		string(f.inv.ID)).Scan(&n); err != nil {
		t.Fatalf("count queue: %v", err)
	}
	return n
}

func TestComposedSRE_M5_MCPRequestExecutionQueuesOnceAndNeverExecutes(t *testing.T) {
	t.Parallel()
	f := newM5Fixture(t, "mcp_queue")
	inv := map[string]any{"database": "m5_db", "investigation_id": string(f.inv.ID)}
	if code, _, _ := f.mcpTool(t, "", "sre_propose_action", inv); code !=
		http.StatusUnauthorized {
		t.Fatalf("no session = %d, want 401", code)
	}
	basic := m5ScopedToken(t, f.pool, mcpScopes(true), nil)
	if _, _, denied := f.mcpTool(t, basic, "sre_propose_action", inv); denied == nil ||
		denied["code"] != float64(-32014) || denied["reason"] != "not_in_toolset" {
		t.Fatalf("missing incident tools = %v, want not_in_toolset", denied)
	}
	if _, _, rpcErr := f.mcpTool(t, f.viewer, "sre_propose_action", inv); rpcErr == nil ||
		rpcErr["code"] != float64(-32001) {
		t.Fatalf("viewer propose = %v, want -32001", rpcErr)
	}
	_, proposal, rpcErr := f.mcpTool(t, f.operator, "sre_propose_action", inv)
	if rpcErr != nil || proposal["state"] != "proposed" {
		t.Fatalf("operator propose = %v / %v", proposal, rpcErr)
	}
	target, _ := proposal["target"].(map[string]any)
	if target["pid"] != float64(f.chain.holderPID) {
		t.Fatalf("proposal target = %v, want the holder %d", target, f.chain.holderPID)
	}
	req := map[string]any{"database": "m5_db", "proposal_id": proposal["id"]}
	if _, _, rpcErr := f.mcpTool(t, f.viewer, "sre_request_execution", req); rpcErr == nil ||
		rpcErr["code"] != float64(-32001) {
		t.Fatalf("viewer request = %v, want -32001", rpcErr)
	}
	if n := f.queueRows(t); n != 0 {
		t.Fatalf("a refused viewer created %d approval items", n)
	}
	var queueID any
	for i := 0; i < 2; i++ {
		_, got, rpcErr := f.mcpTool(t, f.operator, "sre_request_execution", req)
		approval, _ := got["approval"].(map[string]any)
		if rpcErr != nil || got["state"] != "requested" || approval["queue_id"] == nil {
			t.Fatalf("operator request %d = %v / %v", i, got, rpcErr)
		}
		if queueID != nil && approval["queue_id"] != queueID {
			t.Fatalf("second request queued %v, first %v", approval["queue_id"], queueID)
		}
		queueID = approval["queue_id"]
	}
	if n := f.queueRows(t); n != 1 {
		t.Fatalf("approval items = %d, want exactly 1", n)
	}
	f.assertNoExecution(t)
}

func (f *m5Fixture) assertNoExecution(t *testing.T) {
	t.Helper()
	select {
	case err := <-f.chain.done:
		t.Fatalf("request_execution executed: the blocker ended (%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	var cancels int
	err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.action_log
		WHERE action_type = 'cancel_backend' AND sql_executed = $1`,
		fmt.Sprintf("SELECT pg_cancel_backend(%d)", f.chain.holderPID)).Scan(&cancels)
	if err != nil {
		t.Fatalf("count cancel attempts: %v", err)
	}
	if cancels != 0 {
		t.Fatalf("action_log records %d cancels after request_execution", cancels)
	}
}

func TestSREActionsWiringNeedsItsDependencies(t *testing.T) {
	if _, err := newSREActions(sreActionDeps{}); err == nil {
		t.Fatal("actions without a service, pool or executor were built")
	}
	if d := config.DefaultConfig().SRE.Actions; !d.Proposals || !d.RequestApproval {
		t.Fatalf("defaults = %+v, want proposals and approval requests on", d)
	}
}

// Construction must preserve existing SRE actions while withholding only the
// typed maintenance bridge when retention cannot reach its target records.
func TestSREActionsWiringMaintenanceNeedsColocatedRetention(t *testing.T) {
	const controlURL = "postgres://control@127.0.0.1:1/owned?sslmode=disable"
	for _, tc := range []struct {
		name, target         string
		denied               bool
		maintenance, warning bool
	}{
		{name: "same target separate pool", target: controlURL, maintenance: true},
		{name: "same database different identity", target: "postgres://operator@127.0.0.1:1/owned?sslmode=disable", maintenance: true},
		{name: "separate database", target: "postgres://control@127.0.0.1:1/other?sslmode=disable", warning: true},
		{name: "separate port", target: "postgres://control@127.0.0.1:2/owned?sslmode=disable", warning: true},
		{name: "separate host", target: "postgres://control@127.0.0.2:1/owned?sslmode=disable", warning: true},
		{name: "source denied", target: controlURL, denied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Lazy pools target closed loopback ports. No network or SQL is needed to
			// decide whether local retention can protect this maintenance topology.
			control, err := pgxpool.New(context.Background(), controlURL)
			if err != nil {
				t.Fatal(err)
			}
			defer control.Close()
			target, err := pgxpool.New(context.Background(), tc.target)
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			st, err := sre.NewPostgresStore(control, sre.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			svc := sre.NewService("owned", &sre.Coordinator{}, st)
			cfg := config.DefaultConfig()
			ex := executor.New(target, cfg, time.Time{}, func(string, string, ...any) {})
			var readPolicy *probes.ReadPolicy
			if tc.denied {
				readPolicy = &probes.ReadPolicy{Version: 1, Scope: "database", Database: "owned", Binding: probes.PoolBinding(target), Allowed: []probes.ID{probes.StatDatabase}}
			}
			warnings := 0
			actions, err := newSREActions(sreActionDeps{service: svc, monitored: target, executor: ex, name: "owned", settings: cfg.SRE.Actions, readPolicy: readPolicy, logFn: func(level, _ string, _ ...any) {
				if level == "WARN" {
					warnings++
				}
			}})
			if err != nil || actions == nil {
				t.Fatalf("existing SRE actions lost: actions=%v err=%v", actions, err)
			}
			if got := actions.MaintenanceService() != nil; got != tc.maintenance {
				t.Fatalf("maintenance attached=%v, want %v; control=%s target=%s warnings=%d", got, tc.maintenance, probes.PoolBinding(control), probes.PoolBinding(target), warnings)
			}
			if got := warnings > 0; got != tc.warning {
				t.Fatalf("topology warning=%v, want %v", got, tc.warning)
			}
		})
	}
}
