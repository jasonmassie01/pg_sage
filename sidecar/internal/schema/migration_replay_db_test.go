package schema

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Count time inside actual network calls separately from client work.
// No SQL text or arguments are retained.
type replayTrace struct {
	count  atomic.Int64
	tables atomic.Int64
	nanos  atomic.Int64
}

type replayTraceKey struct{}

func (tr *replayTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "FROM information_schema.tables") {
		tr.tables.Add(1)
	}
	tr.count.Add(1)
	return context.WithValue(ctx, replayTraceKey{}, time.Now())
}

func (tr *replayTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn,
	_ pgx.TraceQueryEndData) {
	if start, ok := ctx.Value(replayTraceKey{}).(time.Time); ok {
		tr.nanos.Add(int64(time.Since(start)))
	}
}

func TestSealedReplayLeavesLedgerUnchangedWithReaders(t *testing.T) {
	pool := freshSchemaPool(t, "sealed_replay")
	before := ledgerRows(t, pool)
	if len(before) < len(migrationSteps()) {
		t.Fatalf("only %d ledger rows before replay", len(before))
	}
	holdLocks(t, pool, "ACCESS SHARE", "")
	trace := new(replayTrace)
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = trace
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	boot, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(boot.Close)
	if err := boot.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := Bootstrap(ctx, boot); err != nil {
		t.Fatalf("second boot: %v", err)
	}
	elapsed := time.Since(start)
	queryTime := time.Duration(trace.nanos.Load())
	t.Logf("sealed boot %s, %d queries %s, outside queries %s",
		elapsed, trace.count.Load(), queryTime, elapsed-queryTime)
	if trace.count.Load() == 0 || queryTime <= 0 {
		t.Fatal("no query timing observed")
	}
	if n := trace.tables.Load(); n != 1 {
		t.Fatalf("expected one base table catalog query on sealed boot, got %d", n)
	}
	if after := ledgerRows(t, pool); !maps.Equal(before, after) {
		t.Fatalf("replay changed ledger checksums (%d to %d steps)", len(before), len(after))
	}
}

func TestSealedReplayCatalogFailureNeverAttemptsTableCreation(t *testing.T) {
	for _, cause := range []error{context.DeadlineExceeded, errors.New("permission denied")} {
		db := &fakeStepDB{rowErr: cause}
		err := ensureTablesExist(context.Background(), db)
		if !errors.Is(err, cause) || db.queries != 1 || len(db.execs) != 0 || db.begins != 0 {
			t.Fatalf("failed probe: %v, reads=%d transactions=%d writes=%d",
				err, db.queries, db.begins, len(db.execs))
		}
	}
}
