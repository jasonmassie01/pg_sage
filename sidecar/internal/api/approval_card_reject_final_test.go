package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

func TestApprovalRejectMalformedReview(t *testing.T) {
	for _, raw := range []string{
		`{"reason":"try","cardHash":"stale"}`,
		`{"reason":"try","database":"billing"}`,
		`{"reason":"try","card_hash":"stale","card_hash":"CURRENT"}`,
		`{"reason":"try","CARD_HASH":"CURRENT"}`,
		`{"reason":"try","reason":"other"}`,
		`{"reason":"try"} {"card_hash":"stale"}`,
		`{"reason":"try"}` + strings.Repeat(" ", 16384),
	} {
		fx := newCardFixture(t)
		before := bindingState(t, fx, "orders")
		h := fx.router(t, operatorUser())
		input := strings.ReplaceAll(raw, "CURRENT", fx.cardHash(t))
		req := httptest.NewRequest(http.MethodPost, bindingCardURL(fx, "/reject"),
			strings.NewReader(input))
		req.Header.Set("Content-Type", "application/json")
		code, body := serveJSON(h, req)
		if code != 400 || body["code"] != "invalid_request" ||
			bindingState(t, fx, "orders") != before {
			t.Errorf("ambiguous body %.64q used legacy rejection, status %d", raw, code)
		}
	}
}

func TestApprovalRejectPublicationReplay(t *testing.T) {
	fx := newCardFixture(t)
	h := fx.router(t, operatorUser())
	original := fx.mgr.GetInstance("orders")
	hash := fx.cardHash(t)
	next := &fleet.DatabaseInstance{Name: original.Name, Pool: original.Pool,
		RegisteredAt: original.RegisteredAt, Executor: fx.exec, Status: &fleet.InstanceStatus{}}
	err := fx.mgr.WithLifecycle(t.Context(), func(op *fleet.LifecycleMutation) error {
		if err := op.DetachInstance(original); err != nil {
			return err
		}
		return op.PublishRegistration(next)
	})
	if err != nil {
		t.Fatal(err)
	}
	before := bindingState(t, fx, "orders")
	for _, verb := range []string{"approve", "bulk", "reject"} {
		checkStaleReview(t, h, fx.queueID, verb, "orders", hash)
	}
	if before != bindingState(t, fx, "orders") {
		t.Fatal("old review changed replacement work")
	}
	code, list := cardCall(t, h, http.MethodGet, "/api/v1/approvals?database=orders", nil)
	rows, _ := list["cards"].([]any)
	fresh := fx.cardHash(t)
	found := false
	for _, row := range rows {
		card, _ := row.(map[string]any)
		if card["queue_id"] == float64(fx.queueID) && card["database"] == "orders" {
			found = card["card_hash"] == fresh
		}
	}
	if !found || code != 200 || fresh == hash {
		t.Fatal("list and detail must agree on a new fingerprint for the replacement")
	}
	code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"), rejectBody(fresh))
	status, reason := fx.status(t)
	if code != 200 || status != "rejected" || reason != "duplicate work" || body["ok"] != true {
		t.Fatalf("fresh reject returned %d, queue %s %q", code, status, reason)
	}
}

func TestApprovalRejectAfterQueueLockWait(t *testing.T) {
	fx := newCardFixture(t)
	before := bindingState(t, fx, "orders")
	h := fx.router(t, operatorUser())
	hash := fx.cardHash(t)
	tx, err := fx.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(t.Context()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("writer rollback: %v", err)
		}
	}()
	// Same SQL, same finding, and even the same immutable proposal reference.
	// Only the proposal timestamp reveals that the row has been reused.
	err = tx.QueryRow(t.Context(), `UPDATE sage.action_queue q
		SET proposed_at = proposed_at + interval '1 second'
		WHERE id = $1 RETURNING to_jsonb(q)::text`, fx.queueID).Scan(&before.queue)
	if err != nil {
		t.Fatal(err)
	}
	response := make(chan int, 1)
	go func() {
		code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"),
			rejectBody(hash))
		if body["code"] != "content_changed" {
			code = -code
		}
		response <- code
	}()
	waitForRejection(t, tx)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-response:
		if code != http.StatusConflict || before != bindingState(t, fx, "orders") {
			t.Fatalf("waiting decision accepted revised work or misreported it, code %d", code)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("the rejection stayed blocked after the editor committed")
	}
}

func waitForRejection(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		// Refresh pg_stat_activity so this transaction sees new connections.
		if _, err := tx.Exec(ctx, "SELECT pg_stat_clear_snapshot()"); err != nil {
			t.Fatalf("refreshing session statistics: %v", err)
		}
		var blocked bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&blocked)
		if err != nil {
			t.Fatalf("observing the competing row lock: %v", err)
		}
		if blocked {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("no competing rejection reached the writer's row lock")
		}
	}
}

func TestApprovalRejectReadOnlyFailure(t *testing.T) {
	fx := newCardFixture(t)
	cfg := fx.pool.Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	p, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	fx.mgr = fleet.NewManager(config.DefaultConfig())
	fx.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: p,
		Executor: fx.exec, Status: &fleet.InstanceStatus{}})
	before := pinnedRejectionState(t, fx)
	h := fx.router(t, operatorUser())
	code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"),
		rejectBody(fx.cardHash(t)))
	msg, _ := body["error"].(string)
	if code != 500 || msg == "" || strings.Contains(msg, "SQLSTATE") || body["ok"] == true ||
		before != pinnedRejectionState(t, fx) {
		t.Fatalf("write failure reported as a decision or leaked internals, code %d", code)
	}
}

// A second set uses escaped JSON keys. Duplicate semantics must remain
// invalid after decoding, while a single correctly escaped key still works.
func TestApprovalRejectEscapedKeys(t *testing.T) {
	fx := newCardFixture(t)
	h := fx.router(t, operatorUser())
	hash := fx.cardHash(t)
	before := bindingState(t, fx, "orders")
	send := func(raw string) (int, map[string]any) {
		input := strings.ReplaceAll(raw, "CURRENT", hash)
		req := httptest.NewRequest(http.MethodPost, bindingCardURL(fx, "/reject"),
			strings.NewReader(input))
		req.Header.Set("Content-Type", "application/json")
		return serveJSON(h, req)
	}
	for _, raw := range []string{
		`{"reason":"ok","card_hash":null,"card\u005fhash":"CURRENT"}`,
		`{"reason":"first","re\u0061son":"second","card_hash":"CURRENT"}`,
		`{"reason":"ok","card\u0020hash":"CURRENT"}`,
		`{"reason":"ok","card_hash":"CURRENT"} []`,
	} {
		code, body := send(raw)
		if code != 400 || body["code"] != "invalid_request" ||
			bindingState(t, fx, "orders") != before {
			t.Fatalf("ambiguous escaped body returned %d", code)
		}
	}
	code, body := send(`{"re\u0061son":"valid","card\u005fhash":"CURRENT"}`)
	status, reason := fx.status(t)
	if code != 200 || body["ok"] != true || status != "rejected" || reason != "valid" {
		t.Fatalf("valid escaped body returned %d, status %s, reason %q", code, status, reason)
	}
}

func TestApprovalRejectRepublishBeforeCommit(t *testing.T) {
	fx := newCardFixture(t)
	tr := traceReject(t, fx, "UPDATE sage.action_queue", func() {
		fx.mgr.RegisterInstance(fx.mgr.GetInstance("orders"))
	})
	h := fx.router(t, operatorUser())
	hash := fx.cardHash(t)
	before := pinnedRejectionState(t, fx)
	key := before.registered.RegistrationKey()
	tr.armed.Store(true)
	code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"), rejectBody(hash))
	if tr.armed.Load() || key == before.registered.RegistrationKey() || code != 409 ||
		body["code"] != "content_changed" || pinnedRejectionState(t, fx) != before {
		t.Fatalf("republished %t, stale reject %d, code %v", !tr.armed.Load(), code, body["code"])
	}
}
