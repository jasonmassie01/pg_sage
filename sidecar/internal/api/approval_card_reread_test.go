package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// A competing commit just after the queue read must not attach the new decision
// to an old card. Use another connection so that the tracer never waits on itself.
type afterCardRow struct {
	once  sync.Once
	apply func()
}

type cardQueryMark struct{}

func (a *afterCardRow) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "FROM sage.action_queue q") {
		return context.WithValue(ctx, cardQueryMark{}, true)
	}
	return ctx
}

func (a *afterCardRow) TraceQueryEnd(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryEndData) {
	if data.Err == nil && ctx.Value(cardQueryMark{}) == true {
		a.once.Do(a.apply)
	}
}

func withCardRowHook(t *testing.T, fx *cardFixture, hook func()) {
	t.Helper()
	cfg := fx.pool.Config()
	cfg.ConnConfig.Tracer = &afterCardRow{apply: hook}
	p, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	fx.mgr = fleet.NewManager(config.DefaultConfig())
	fx.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: p,
		Executor: fx.exec, Status: &fleet.InstanceStatus{}})
}

func TestApprovalCardBindingConcurrentRevision(t *testing.T) {
	fx := newCardFixture(t)
	changed := false
	withCardRowHook(t, fx, func() {
		_, err := fx.pool.Exec(t.Context(), `UPDATE sage.action_queue
			SET rollback_sql = 'SELECT 1' WHERE id = $1`, fx.queueID)
		if err != nil {
			t.Fatal(err)
		}
		changed = true
	})
	h := fx.router(t, operatorUser())
	path := bindingCardURL(fx, "")
	code, body := cardCall(t, h, http.MethodGet, path, nil)
	if !changed || code != http.StatusConflict || body["card"] != nil ||
		body["error"] == nil || body["eligible"] == true {
		t.Fatalf("changed %t, stale card GET %d, eligibility %v", changed, code, body["eligible"])
	}
	code, body = cardCall(t, h, http.MethodGet, path, nil)
	if code != http.StatusOK || body["card"] == nil || fx.executions(t) != 0 {
		t.Fatalf("fresh card GET %d, executions %d", code, fx.executions(t))
	}
}

func TestApprovalCardBindingRegistrationSwap(t *testing.T) {
	for _, list := range []bool{true, false} {
		t.Run(map[bool]string{true: "list", false: "detail"}[list], func(t *testing.T) {
			fx := newCardFixture(t)
			next := &fleet.DatabaseInstance{Name: "orders", Pool: fx.pool,
				Executor: fx.exec, Status: &fleet.InstanceStatus{}}
			withCardRowHook(t, fx, func() { fx.mgr.RegisterInstance(next) })
			h := fx.router(t, operatorUser())
			path := bindingCardURL(fx, "")
			if list {
				path = "/api/v1/approvals?database=orders"
			}
			code, body := cardCall(t, h, http.MethodGet, path, nil)
			if fx.mgr.GetInstance("orders") != next || code != http.StatusConflict ||
				body["card"] != nil || body["cards"] != nil || body["error"] == nil {
				t.Fatalf("expected change notice without stale cards, GET %d", code)
			}
			code, body = cardCall(t, h, http.MethodGet, path, nil)
			if code != http.StatusOK || (body["card"] == nil && body["cards"] == nil) {
				t.Fatalf("fresh GET did not recover after replacement, status %d", code)
			}
		})
	}
}
