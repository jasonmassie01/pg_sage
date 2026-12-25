package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The second physical database deliberately reuses the first one's local ID.
func secondBindingCard(t *testing.T, orders *cardFixture) *cardFixture {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "approval_binding"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE public.binding_sample (id int)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `SELECT setval(
		pg_get_serial_sequence('sage.action_queue', 'id'), $1, false)`, orders.queueID); err != nil {
		t.Fatal(err)
	}
	fx := &cardFixture{pool: pool, mgr: orders.mgr, table: "binding_sample",
		sql: "ANALYZE public.binding_sample"}
	fx.findingID, fx.queueID = fx.queue(t, fx.sql)
	if fx.queueID != orders.queueID {
		t.Fatal("fixture did not reuse the same local ID")
	}
	cfg := config.DefaultConfig()
	fx.exec = executor.New(pool, cfg, time.Time{}, func(string, string, ...any) {})
	fx.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "billing", Pool: pool,
		Executor: fx.exec, Status: &fleet.InstanceStatus{}})
	return fx
}

type bindingSnapshot struct {
	queue, finding, ledger, attempts string
	registered                       *fleet.DatabaseInstance
}

func bindingState(t *testing.T, fx *cardFixture, db string) bindingSnapshot {
	t.Helper()
	s := bindingSnapshot{registered: fx.mgr.GetInstance(db)}
	if s.registered == nil || s.registered.Pool != fx.pool {
		t.Fatalf("incorrect target %s", db)
	}
	err := fx.pool.QueryRow(t.Context(), `SELECT to_jsonb(q)::text, to_jsonb(f)::text,
		(SELECT coalesce(jsonb_agg(to_jsonb(a) ORDER BY id)::text,'[]')
		   FROM sage.action_log a WHERE sql_executed = $2),
		(SELECT coalesce(jsonb_agg(to_jsonb(e) ORDER BY id)::text,'[]')
		   FROM sage.execution_attempt e WHERE operation = $2 OR finding_id = $3)
		FROM sage.action_queue q JOIN sage.findings f ON q.finding_id = f.id
		WHERE q.id = $1 AND f.id = $3`, fx.queueID, fx.sql, fx.findingID).
		Scan(&s.queue, &s.finding, &s.ledger, &s.attempts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestApprovalCardBindingTwoPhysicalScopes(t *testing.T) {
	orders := newCardFixture(t)
	billing := secondBindingCard(t, orders)
	h := orders.router(t, testAdminUser())
	hash := orders.cardHash(t)
	first := bindingState(t, orders, "orders")
	second := bindingState(t, billing, "billing")
	items := []map[string]any{{"id": orders.queueID, "database": "orders", "card_hash": hash}}
	payload := map[string]any{"hours": 1, "reason": "binding test", "card_hash": hash,
		"family": "hygiene", "class": "analyze_table", "items": items}
	target := fmt.Sprintf("/api/v1/approvals/%d/", orders.queueID)
	for _, verb := range []string{"snooze", "reject", "approve", "approve-and-allow", "bulk"} {
		path := target + verb
		if verb == "bulk" {
			path = bulkApprovePath
		}
		for _, query := range []string{"?database=orders&database=billing",
			"?database=%zz&database=orders", "?database=orders&%64atabase=billing",
			"?database=orders&database=", "?database=orders;database=billing"} {
			code, body := cardCall(t, h, http.MethodPost, path+query, payload)
			if code != http.StatusBadRequest || body["error"] == nil {
				t.Errorf("ambiguous %s %s = %d", verb, query, code)
			}
		}
		if bindingState(t, orders, "orders") != first || bindingState(t, billing, "billing") != second {
			t.Fatalf("%s changed a queue, active finding, registration, ledger or attempt", verb)
		}
	}
}

func TestApprovalCardBindingEmptyQueryScope(t *testing.T) {
	fx := newCardFixture(t)
	h := fx.router(t, operatorUser())
	path := fmt.Sprintf("/api/v1/approvals/%d", fx.queueID)
	for _, q := range []string{"?database=%00", "?database=%zz", "?database", "?database="} {
		code, body := cardCall(t, h, http.MethodGet, path+q, nil)
		if code != http.StatusBadRequest || body["card"] != nil {
			t.Errorf("invalid scope %s used the only database, status %d", q, code)
		}
	}
}
