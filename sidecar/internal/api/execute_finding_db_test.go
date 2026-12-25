package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestManualExecuteUsesOnlyStoredIndexUndo(t *testing.T) {
	fx := newCardFixture(t)
	ctx := context.Background()
	name := fx.table + "_id_fk_idx"
	sql := "CREATE INDEX CONCURRENTLY " + name + " ON public." + fx.table + " (id);"
	undo := "DROP INDEX CONCURRENTLY IF EXISTS public." + name + ";"
	const update = `UPDATE sage.findings SET category='missing_fk_index',recommended_sql=$1,
    rollback_sql=$2, detail='{"constraint":"orders_fkey","fk_columns":["id"]}'
    WHERE id=$3`
	fx.sql = sql
	if _, err := fx.pool.Exec(ctx, update, sql, nil, fx.findingID); err != nil {
		t.Fatal(err)
	}
	h := fx.router(t, testAdminUser())
	body := map[string]any{"database": "orders", "finding_id": fx.findingID, "sql": sql}
	send := func() int {
		status, result := cardCall(t, h, http.MethodPost, "/api/v1/actions/execute", body)
		t.Logf("execute: %d %v", status, result)
		return status
	}
	if got := send(); got != http.StatusConflict || fx.executions(t) != 0 {
		t.Fatalf("missing undo: %d", got)
	}
	if _, err := fx.pool.Exec(ctx, update, sql, undo, fx.findingID); err != nil {
		t.Fatal(err)
	}
	body["rollback_sql"] = "DROP INDEX CONCURRENTLY IF EXISTS public.unrelated;"
	if got := send(); got != http.StatusConflict || fx.executions(t) != 0 {
		t.Fatalf("substituted inverse: %d", got)
	}
	delete(body, "rollback_sql")
	if got := send(); got != http.StatusOK || fx.executions(t) != 1 {
		t.Fatalf("execute: %d", got)
	}
	var stored string
	var valid bool
	err := fx.pool.QueryRow(ctx, `SELECT rollback_sql, (SELECT indisvalid FROM pg_index
    WHERE indexrelid=to_regclass($2)) FROM sage.action_log WHERE sql_executed=$1`,
		sql, "public."+name).Scan(&stored, &valid)
	want := "DROP INDEX CONCURRENTLY IF EXISTS " + pgx.Identifier{"public", name}.Sanitize()
	if err != nil || stored != want || !valid {
		t.Fatalf("valid=%v inverse=%q want %q: %v", valid, stored, want, err)
	}
}
