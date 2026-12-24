package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/store"
)

func TestIndexDropApproval_KeptChangedAfterApproval(t *testing.T) {
	fx := newDropFixture(t, "CREATE INDEX st_a ON public.orders (status);"+
		"CREATE INDEX st_b ON public.orders (status)")
	fx.runRules(t, "duplicate_index", "public.st_b")
	fx.queueCard(t)
	s := store.NewActionStore(fx.pool)
	action, err := s.Approve(t.Context(), fx.queueID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.pool.Exec(t.Context(), "DROP INDEX public.st_a"); err != nil {
		t.Fatal(err)
	}
	body := waitForApproved(t.Context(), s, fx.exec, *action, 1, func() {})
	status, reason := fx.status(t)
	if body["code"] != "changed_meanwhile" || body["ok"] != false || body["status"] != "failed" ||
		status != "superseded" || reason != "changed_meanwhile" || fx.executions(t) != 0 ||
		fx.definition(t, "public.st_b") == "" {
		t.Fatalf("after the yes = %v queue=%s (%s)", body, status, reason)
	}
}

func TestIndexDropApproval_MissingPrivilegeLeavesQuestionOpen(t *testing.T) {
	fx := newDropFixture(t, "CREATE INDEX st_a ON public.orders (status);"+
		"CREATE INDEX st_b ON public.orders (status);"+
		"REVOKE CREATE ON SCHEMA public FROM PUBLIC")
	fx.runRules(t, "duplicate_index", "public.st_b")
	hash := fx.queueCard(t)
	cfg := fx.pool.Config()
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE pg_read_all_data")
		return err
	}
	actor, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer actor.Close()
	fx.exec.WithActionPool(actor)
	code, body := fx.approve(t, hash)
	status, _ := fx.status(t)
	if code != 409 || body["code"] != "missing_privilege" || status != "pending" ||
		fx.executions(t) != 0 || fx.definition(t, "public.st_b") == "" {
		t.Fatalf("after revoke = %d %v queue=%s", code, body, status)
	}
}
