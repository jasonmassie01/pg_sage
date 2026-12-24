//go:build integration

package catalogfacts

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Transaction-scoped fixture, rolled back even on failure. No global state.
func TestReachableSequenceTypes(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
CREATE TEMP SEQUENCE seq_facts;
CREATE TEMP TABLE parent_facts(id bigint PRIMARY KEY DEFAULT nextval('seq_facts'));
CREATE TEMP TABLE child_facts(id integer PRIMARY KEY REFERENCES parent_facts);
CREATE TEMP TABLE grand_facts(id smallint REFERENCES child_facts);
CREATE TEMP SEQUENCE offline_facts;`)
	if err != nil {
		t.Fatal(err)
	}
	const sql = CounterColumns + `
    SELECT a.attname, a.atttypid::regtype::text, a.keyed
    FROM narrow_counter a WHERE seqid='seq_facts'::regclass`
	var name, typ string
	var unique bool
	if err := tx.QueryRow(ctx, sql).Scan(&name, &typ, &unique); err != nil {
		t.Fatal(err)
	}
	if name != "id" || typ != "smallint" || !unique {
		t.Fatalf("%q %s %v", name, typ, unique)
	}
	var n int
	err = tx.QueryRow(ctx, CounterColumns+`SELECT count(*) FROM narrow_counter
        WHERE seqid='offline_facts'::regclass`).Scan(&n)
	if err != nil || n != 0 {
		t.Errorf("unused counter matched %d, %v", n, err)
	}
}
