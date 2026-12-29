//go:build integration

package plan

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// The attachment runs in isolation on deliberately nullable data. Reuse the
// generated SQL and the same table for both controls. No concurrent fixture:
// TestColumnSwapOnlineUnderWrites covers the complete swap with active writers.
func TestReaderEightKeyOnServer(t *testing.T) {
	ctx := context.Background()
	pool := planDBPool(t)
	swapSchema(t, pool,
		"CREATE TABLE swap09b.orders(id integer PRIMARY KEY)",
		"INSERT INTO swap09b.orders VALUES (1)")
	facts, err := readFacts(t, pool, "orders", "id")
	if err != nil {
		t.Fatal(err)
	}
	req := intReq()
	req.Schema = "swap09b"
	p := mustSwap(t, facts, req)
	sql := func(name string) string { return stepByName(t, p, name).SQL }
	execAll(t, pool, sql("add_column"), sql("build_unique_index"), sql("drop_primary_key"),
		sql("drop_old_not_null"), sql("rename_old_column"), sql("rename_new_column"))
	attach := sql("attach_primary_key")
	_, err = pool.Exec(ctx, attach)
	var failure *pgconn.PgError
	if !errors.As(err, &failure) || failure.Code != "23502" {
		t.Fatalf("unproven primary key on a NULL row: got %v, want 23502", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, uniqueErr := tx.Exec(ctx, strings.Replace(attach, "PRIMARY KEY", "UNIQUE", 1))
	if err := tx.Rollback(ctx); err != nil || uniqueErr != nil {
		t.Fatalf("unique control: %v, rollback: %v", uniqueErr, err)
	}
	execAll(t, pool, "UPDATE swap09b.orders SET id = id__swap_old", sql("set_not_null"), attach)
	key, err := readFacts(t, pool, "orders", "id")
	if err != nil || !key.Column.NotNull || key.Column.Type != "bigint" || key.PrimaryKey == nil ||
		key.PrimaryKey.Constraint != "orders_pkey" || len(key.PrimaryKey.Columns) != 1 ||
		key.PrimaryKey.Columns[0] != "id" {
		t.Fatalf("after proof and primary attachment: %+v %v", key, err)
	}
}
