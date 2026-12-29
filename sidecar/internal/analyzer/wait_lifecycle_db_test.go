package analyzer

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/baseline"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Interleave two independent analyzers deterministically, including the interval
// between scoring and committing a clear. Only wait samples and baseline values
// are scripted. Rows, suppression checks and clearance use the real store.
func TestWaitLifecycleWriters(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "wait_lifecycle"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{
		"late learning", "late normal", "late insert", "refresh before score",
		"refresh after score", "restart after calm", "past observations", "read gap",
	} {
		t.Run(mode, func(t *testing.T) {
			mustExec(t, pool, "DELETE FROM sage.findings WHERE object_identifier=$1", waitSeries)
			h := &signalHistory{a: &Analyzer{pool: pool}, d: &alertingDispatcher{}}
			checkWaitWriters(t, h, mode)
		})
	}
}

func checkWaitWriters(t *testing.T, h *signalHistory, mode string) {
	t.Helper()
	hist := newFakeBaselines()
	peer := signalAnomaly(t, h, hist)
	observeWaitSeries(t, peer, tuesday0900.Add(-time.Minute), 0, false, false)
	key := baseline.Key{Metric: MetricWaitSessions, Key: "Buffer"}
	if mode != "late learning" {
		hist.seed("orders", key, 33, 1, 1, 1, 1)
	}
	var finish func()
	if mode == "late insert" {
		finish = delayQuietWait(t, peer, tuesday0900)
	}
	writer, seeded := openSignalAnomaly(t, h)
	at := tuesday0900.Add(2 * time.Minute)
	switch mode {
	case "late insert":
		finish()
	case "late learning":
		observeWaitSeries(t, peer, at, 0, false, true)
		hist.seed("orders", key, 33, 1, 1, 1, 1)
	case "late normal":
		observeWaitSeries(t, peer, at, 0, false, true)
		peer = signalAnomaly(t, h, hist)
	case "restart after calm":
		observeWaitSeries(t, writer, at, 0, false, true)
		peer = signalAnomaly(t, h, seeded)
	case "read gap":
		observeWaitSeries(t, writer, at, 0, false, true)
		interruptWaitRead(t, writer, at.Add(time.Minute))
		peer = writer
	case "past observations":
		observeWaitSeries(t, writer, at.Add(2*time.Minute), 35, false, true)
		observeWaitSeries(t, peer, at, 0, false, true)
		observeWaitSeries(t, peer, at.Add(time.Minute), 0, false, true)
	default:
		peer = signalAnomaly(t, h, seeded)
		observeWaitSeries(t, peer, at, 0, false, true)
		if mode == "refresh after score" {
			finish = delayQuietWait(t, peer, at.Add(time.Minute))
		}
		observeWaitSeries(t, writer, at.Add(2*time.Minute), 35, false, true)
		if finish != nil {
			finish()
		}
	}
	requireWaitRecovery(t, h, peer, at.Add(3*time.Minute))
}

func delayQuietWait(t *testing.T, a *Analyzer, at time.Time) func() {
	t.Helper()
	cur, prev := snapPair(at)
	got := runAnomalyCycle(a, cur, prev)
	if len(got) != 0 {
		t.Fatalf("unexpected findings for quiet graph: %v", got)
	}
	return func() {
		if err := a.finalizeCycle(context.Background(), got, a.eval.resolvable(got)); err != nil {
			t.Fatal(err)
		}
	}
}

func interruptWaitRead(t *testing.T, a *Analyzer, at time.Time) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cur, prev := snapPair(at)
	a.eval = newCycleEval()
	got := a.runWorkloadAnomaly(ctx, cur, prev)
	if len(got) > 0 || a.eval.resolvable(got)[CategoryWorkloadAnomaly] {
		t.Fatalf("cancelled read yielded a verdict: %+v", got)
	}
}

func requireWaitRecovery(t *testing.T, h *signalHistory, a *Analyzer, at time.Time) {
	t.Helper()
	if open := countFindingRows(t, a.pool, CategoryWorkloadAnomaly, waitSeries, "open"); open != 1 {
		t.Errorf("peer lost the open wait before recovery: %d open", open)
	}
	observeWaitSeries(t, a, at, 0, false, true)
	if h.d.count() != 1 || h.d.events[0].Resolve {
		t.Errorf("premature closure: %+v", h.d.events)
	}
	observeWaitSeries(t, a, at.Add(time.Minute), 0, false, false)
	if h.d.count() != 2 || !h.d.events[1].Resolve ||
		h.d.events[0].DedupKey != h.d.events[1].DedupKey {
		t.Errorf("want one matching close after two normal samples: %+v", h.d.events)
	}
}
