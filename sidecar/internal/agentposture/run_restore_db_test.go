package agentposture

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Interrupt only the rollback command after PostgreSQL cancels the slow
// detector. The snapshot, statement timeout and SQL errors are all real.
// Each test owns one pool and runs its detectors serially on one connection.
type interruptedRestore struct {
	interrupt  int
	slow, next int
	aborted    bool
}

func (f *interruptedRestore) TraceQueryStart(ctx context.Context, conn *pgx.Conn,
	q pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.Contains(q.SQL, "/* agent_posture AP-03 */"):
		f.slow++
	case strings.Contains(q.SQL, "/* agent_posture AP-04 */"):
		f.next++
	case f.slow > 0 && f.interrupt > 0 &&
		strings.Contains(strings.ToLower(q.SQL), "rollback to"):
		f.aborted = conn.PgConn().TxStatus() == 'E'
		f.interrupt--
		interrupted, cancel := context.WithCancel(ctx)
		cancel()
		return interrupted
	}
	return ctx
}

func (*interruptedRestore) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func interruptRestore(t *testing.T, n int) (Result, error, *interruptedRestore) {
	t.Helper()
	base, ctx := livePool(t)
	f := &interruptedRestore{interrupt: n}
	cfg := base.Config()
	cfg.ConnConfig.Tracer = f
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	const snapshot = "SELECT pg_backend_pid()::text || ':' || now()::text || " +
		"':' || current_setting('transaction_read_only') || ':' || current_setting('statement_timeout')"
	reg := NewRegistry()
	for _, d := range []Detector{
		sqlDet("AP-01", snapshot+" FROM pg_advisory_xact_lock(684731, pg_backend_pid())"),
		sqlDet("AP-02", "SELECT * FROM no_such_table_posture"),
		sqlDet("AP-03", "SELECT pg_sleep(2)::text"),
		sqlDet("AP-04", snapshot+" WHERE EXISTS (SELECT FROM pg_locks "+
			"WHERE pid=pg_backend_pid() AND locktype='advisory' AND classid=684731 AND granted)"),
	} {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	res, err := RunAll(ctx, pool, RunOptions{Registry: reg, Config: DefaultConfig(),
		StatementTimeout: 300 * time.Millisecond})
	if f.interrupt != 0 || !f.aborted || f.slow != 1 || ctx.Err() != nil {
		t.Fatalf("rollback interruption not isolated: %+v, caller=%v, run=%v", f, ctx.Err(), err)
	}
	return res, err, f
}

func TestRunAll_InterruptedRestoreKeepsEarlierLocks(t *testing.T) {
	res, err, f := interruptRestore(t, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Outcomes) != 2 || len(res.Failed) != 2 || f.next != 1 {
		t.Fatalf("outcomes=%v failures=%v next calls=%d", res.Outcomes, res.Failed, f.next)
	}
	for id, code := range map[string]string{"AP-02": "42P01", "AP-03": "57014"} {
		var pg *pgconn.PgError
		if !errors.As(res.Failed[id], &pg) || pg.Code != code {
			t.Fatalf("%s failure=%v, want %s", id, res.Failed[id], code)
		}
	}
	first, last := res.Outcomes[0], res.Outcomes[1]
	if first.Detector != "AP-01" || last.Detector != "AP-04" ||
		len(first.Findings) != 1 || len(last.Findings) != 1 ||
		first.Findings[0].Object != last.Findings[0].Object ||
		!strings.HasSuffix(last.Findings[0].Object, ":on:300ms") {
		t.Fatalf("lost earlier lock, snapshot or timeout: %v", res.Outcomes)
	}
}

func TestRunAll_UnrecoverableSnapshotStops(t *testing.T) {
	res, err, f := interruptRestore(t, 2)
	var pg *pgconn.PgError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &pg) || pg.Code != "57014" ||
		!strings.Contains(err.Error(), "AP-03") || f.next != 0 ||
		len(res.Outcomes) != 0 || len(res.Failed) != 0 {
		t.Fatalf("broken snapshot: result=%v err=%v next calls=%d", res, err, f.next)
	}
}
