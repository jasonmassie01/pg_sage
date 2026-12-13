package probes

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DisplaySQL on real PostgreSQL (14 to 18).

// Race (activity snapshot): the operator's transaction read the sessions
// before another session opened its transaction. long_transactions'
// display SQL, run next in that transaction, must still list that
// session, although PostgreSQL keeps the first read's snapshot of every
// session until the transaction ends.
func TestDisplaySQL_ListsASessionOpenedAfterTheTransactionsFirstRead(t *testing.T) {
	pool, ctx := livePool(t)
	sql, err := DisplaySQL(LongTransactions)
	if err != nil {
		t.Fatalf("DisplaySQL(long_transactions): %v", err)
	}
	operator, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the operator's session: %v", err)
	}
	defer operator.Release()
	tx, err := operator.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin read only: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var sessions int64
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM pg_catalog.pg_stat_activity").
		Scan(&sessions); err != nil {
		t.Fatalf("first read of the sessions: %v", err)
	}
	pid := openTransactionSession(t, ctx, pool)
	pids, err := displayPIDs(ctx, tx, sql)
	if err != nil {
		t.Fatalf("long_transactions display SQL: %v", err)
	}
	if !pids[pid] {
		t.Fatalf("long_transactions display SQL lists pids %v, not %d, whose transaction "+
			"opened after the transaction's first read of the sessions", pids, pid)
	}
}

// openTransactionSession leaves a session of pool idle in a transaction
// that holds an XID, and returns its pid; cleanup rolls it back.
func openTransactionSession(t *testing.T, ctx context.Context, pool *pgxpool.Pool) int64 {
	t.Helper()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the transaction's session: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "ROLLBACK")
		conn.Release()
	})
	var pid int64
	if err := conn.QueryRow(ctx, "SELECT pg_catalog.pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read the session's pid: %v", err)
	}
	_, err = conn.Conn().PgConn().Exec(ctx, `SET application_name = 'display_snapshot_test';
		BEGIN; SELECT pg_catalog.txid_current();`).ReadAll()
	if err != nil {
		t.Fatalf("open the session's transaction: %v", err)
	}
	return pid
}

// displayPIDs runs display SQL in tx and returns the pids it lists.
func displayPIDs(ctx context.Context, tx pgx.Tx, sql string) (map[int64]bool, error) {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pids := map[int64]bool{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return nil, err
		}
		for i, fd := range rows.FieldDescriptions() {
			if pid, ok := normalize(values[i]).(int64); ok && fd.Name == "pid" {
				pids[pid] = true
			}
		}
	}
	return pids, rows.Err()
}
