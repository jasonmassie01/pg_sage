package api

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/chatops"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// A real competing writer runs once between the specified read and decision.
// The arm switch lets the browser obtain its review first, with the same pool.
type rejectTrace struct {
	query string
	run   func()
	armed atomic.Bool
}

type rejectMark struct{}

func (tr *rejectTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if tr.armed.Load() && strings.Contains(data.SQL, tr.query) {
		return context.WithValue(ctx, rejectMark{}, true)
	}
	return ctx
}

func (tr *rejectTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryEndData) {
	if data.Err == nil && ctx.Value(rejectMark{}) == true && tr.armed.CompareAndSwap(true, false) {
		tr.run()
	}
}

func traceReject(t *testing.T, fx *cardFixture, query string, hook func()) *rejectTrace {
	t.Helper()
	tr := &rejectTrace{query: query, run: hook}
	cfg := fx.pool.Config()
	cfg.ConnConfig.Tracer = tr
	p, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	fx.mgr = fleet.NewManager(config.DefaultConfig())
	fx.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: p,
		Executor: fx.exec, Status: &fleet.InstanceStatus{}})
	return tr
}

// Snapshot the old pool even when the live registration has changed.
func pinnedRejectionState(t *testing.T, fx *cardFixture) bindingSnapshot {
	t.Helper()
	copy := *fx
	copy.pool = fx.mgr.GetInstance("orders").Pool
	return bindingState(t, &copy, "orders")
}

func changeRejection(t *testing.T, fx *cardFixture, signal bool) {
	t.Helper()
	query, id := `UPDATE sage.action_queue SET rollback_sql = 'SELECT 1'
		WHERE id = $1`, fx.queueID
	if signal {
		query, id = `UPDATE sage.findings SET detail = jsonb_set(detail,
			'{signal_target,backend_start}', '"2026-05-10T09:00:01Z"') WHERE id = $1`, fx.findingID
	}
	if tag, err := fx.pool.Exec(t.Context(), query, id); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("competing revision changed %d rows, err %v", tag.RowsAffected(), err)
	}
}

func prepareRejectionSignal(t *testing.T, fx *cardFixture) {
	t.Helper()
	if _, err := fx.pool.Exec(t.Context(), `UPDATE sage.action_queue
		SET action_type = 'cancel_backend', proposed_sql = 'SELECT pg_cancel_backend(217)',
		    action_risk = 'moderate' WHERE id = $1`, fx.queueID); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.pool.Exec(t.Context(), `UPDATE sage.findings
		SET detail = '{"signal_target":{"pid":217,"backend_start":"2026-05-10T09:00:00Z"}}'
		WHERE id = $1`, fx.findingID); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalRejectAfterRead(t *testing.T) {
	for _, kind := range []string{"rollback", "reason-only", "signal"} {
		t.Run(kind, func(t *testing.T) {
			fx := newCardFixture(t)
			query := "FROM sage.action_queue q"
			if kind == "signal" {
				prepareRejectionSignal(t, fx)
				query = "detail FROM sage.findings WHERE id"
			}
			var revised bindingSnapshot
			tr := traceReject(t, fx, query, func() {
				changeRejection(t, fx, kind == "signal")
				revised = pinnedRejectionState(t, fx)
			})
			h := fx.router(t, operatorUser())
			req := rejectBody(fx.cardHash(t))
			if kind == "reason-only" {
				delete(req, "card_hash")
			}
			tr.armed.Store(true)
			code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"), req)
			if tr.armed.Load() || code != 409 || body["code"] != "content_changed" ||
				pinnedRejectionState(t, fx) != revised {
				t.Fatalf("revision applied %t, stale reject %d, code %v", !tr.armed.Load(),
					code, body["code"])
			}
			code, body = cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"),
				rejectBody(fx.cardHash(t)))
			status, reason := fx.status(t)
			if code != 200 || status != "rejected" || body["ok"] != true || reason != "duplicate work" {
				t.Fatalf("fresh review did not recover, %d %s %q", code, status, reason)
			}
		})
	}
}

func TestApprovalRejectRetiredBeforeCommit(t *testing.T) {
	fx := newCardFixture(t)
	var old *fleet.DatabaseInstance
	var next *fleet.DatabaseInstance
	tr := traceReject(t, fx, "UPDATE sage.action_queue", func() {
		err := fx.mgr.WithLifecycle(t.Context(), func(op *fleet.LifecycleMutation) error {
			if err := op.DetachInstance(old); err != nil {
				return err
			}
			return op.PublishRegistration(next)
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	billing := secondBindingCard(t, fx)
	old = fx.mgr.GetInstance("orders")
	next = &fleet.DatabaseInstance{Name: "orders", Pool: billing.pool, Executor: billing.exec,
		Status: &fleet.InstanceStatus{}, RegisteredAt: old.RegisteredAt}
	original := *fx
	original.mgr = fx.mgr.ReadView(map[string]bool{"orders": true})
	before := pinnedRejectionState(t, &original)
	other := bindingState(t, billing, "billing")
	h := fx.router(t, operatorUser())
	hash := fx.cardHash(t)
	tr.armed.Store(true)
	code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"), rejectBody(hash))
	if tr.armed.Load() || fx.mgr.GetInstance("orders") != next || code != 409 ||
		body["code"] != "content_changed" || pinnedRejectionState(t, &original) != before ||
		bindingState(t, billing, "billing") != other {
		t.Fatalf("replacement happened %t, stale reject %d, code %v", !tr.armed.Load(),
			code, body["code"])
	}
}

func TestApprovalRejectChatRace(t *testing.T) {
	cf := newChatCardFixture(t)
	token := cf.issue(t, cf.slackCh)
	observer := *cf.cardFixture
	var revised bindingSnapshot
	withCardRowHook(t, cf.cardFixture, func() {
		changeRejection(t, cf.cardFixture, false)
		revised = bindingState(t, &observer, "orders")
	})
	active := cf.mgr.GetInstance("orders")
	cf.h = newTestRouter(cf.mgr, config.DefaultConfig(), cf.pool,
		&ActionDeps{Fleet: cf.mgr}, nil, nil, &RuntimeDeps{})
	code, body := cf.slackPress(t, "U-OP"+cf.suffix, chatops.SlackCardRejectAction,
		token, testSigningSecret)
	d, err := cf.cards.Lookup(t.Context(), token)
	if code != 409 || body["ok"] == true || body["status"] == "rejected" ||
		bindingState(t, &observer, "orders") != revised || cf.mgr.GetInstance("orders") != active ||
		err != nil || d.UsedAt == nil {
		t.Fatalf("reply %d, status %v, token used %t, err %v", code, body["status"],
			d.UsedAt != nil, err)
	}
}
