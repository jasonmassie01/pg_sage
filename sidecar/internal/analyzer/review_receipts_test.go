package analyzer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

func receiptAnalyzer(t *testing.T) (*Analyzer, context.Context) {
	t.Helper()
	pool, ctx := auditPool(t)
	a := &Analyzer{pool: pool, databaseName: t.Name(), eval: newCycleEval(),
		cfg: config.DefaultConfig(), logFn: func(string, string, ...any) {}}
	a.cfg.Review.Enabled = true
	a.eval.collectedAt = dbNow(t, pool).Add(-time.Minute)
	return a, ctx
}

func assertReceipt(t *testing.T, a *Analyzer, category, want string, missing int) {
	t.Helper()
	var state, version string
	var n int
	var finished, started, expires time.Time
	err := a.pool.QueryRow(context.Background(), `
        SELECT version,state,uncovered,started_at,finished_at,expires_at
        FROM sage.review_producer_receipt WHERE database_name=$1 AND category=$2`,
		a.databaseName, category).Scan(&version, &state, &n, &started, &finished, &expires)
	if err != nil || state != want || n != missing || version != "cycle/1" {
		t.Fatalf("%s receipt version=%s state=%s missing=%d err=%v, want %s/%d",
			category, version, state, n, err, want, missing)
	}
	ttl := 3 * a.cfg.Analyzer.Interval()
	if !started.Equal(a.eval.collectedAt) || finished.Before(started) ||
		expires.Sub(started) != ttl {
		t.Fatalf("%s started=%v finished=%v expires=%v", category, started, finished, expires)
	}
}

func TestReviewReceiptsEvidence(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	a.cfg.Analyzer.IntervalSeconds = 1
	a.eval.evaluated("slow_query", "index_bloat", "query_regression", "unused_index",
		"wal_tuning", "forecast_query_volume")
	a.eval.keep("index_bloat", "first", "second", "second")
	a.eval.fail("query_regression")
	a.eval.disabled = map[string]bool{"unused_index": true}
	a.recordReviewReceipts(ctx, nil)
	assertReceipt(t, a, "slow_query", "success", 0)
	assertReceipt(t, a, "index_bloat", "partial", 2)
	assertReceipt(t, a, "query_regression", "failed", 0)
	assertReceipt(t, a, "unused_index", "disabled", 0)
	assertReceipt(t, a, "wal_tuning", "disabled", 0)
	assertReceipt(t, a, "forecast_query_volume", "disabled", 0)
	assertReceipt(t, a, "invalid_index", "unavailable", 0)
}

type incompleteAdvisor struct{ reportingAdvisor }

func (incompleteAdvisor) LastIncompleteCategories() []string {
	return []string{"wal_tuning"}
}

func TestReviewReceiptsProducerEvidence(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	a.advisor = &incompleteAdvisor{reportingAdvisor{evaluated: []string{
		"connection_tuning", "wal_tuning", "slow_query", "forecast_query_volume"}}}
	a.runAdvisorAndForecaster(ctx)
	a.recordReviewReceipts(ctx, nil)
	assertReceipt(t, a, "connection_tuning", "success", 0)
	assertReceipt(t, a, "wal_tuning", "failed", 0)
	assertReceipt(t, a, "slow_query", "unavailable", 0)
	assertReceipt(t, a, "forecast_query_volume", "disabled", 0)
	if a.eval.resolvable(nil)["wal_tuning"] {
		t.Fatal("incomplete reads cannot resolve prior findings")
	}
	a.eval = newCycleEval()
	a.eval.collectedAt = dbNow(t, a.pool)
	a.advisor = &reportingAdvisor{evaluated: []string{"wal_tuning"}, err: errors.New("lost")}
	a.runAdvisorAndForecaster(ctx)
	a.recordReviewReceipts(ctx, nil)
	assertReceipt(t, a, "connection_tuning", "failed", 0)
	assertReceipt(t, a, "wal_tuning", "failed", 0)
}

func TestReviewReceiptsDoNotRenewOldEvidence(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	a.cfg.Analyzer.IntervalSeconds = 3600
	a.eval.evaluated("slow_query")
	a.recordReviewReceipts(ctx, nil)
	assertReceipt(t, a, "slow_query", "success", 0)
	a.recordReviewReceipts(ctx, errors.New("finding write failed"))
	assertReceipt(t, a, "slow_query", "failed", 0)
	a.recordReviewReceipts(ctx, nil)
	assertReceipt(t, a, "slow_query", "failed", 0)
	old := &Analyzer{cfg: a.cfg, pool: a.pool, databaseName: a.databaseName,
		eval: newCycleEval(), logFn: a.logFn}
	old.eval.collectedAt = a.eval.collectedAt.Add(-time.Minute)
	old.eval.evaluated("slow_query")
	done := make(chan struct{})
	go func() { defer close(done); old.recordReviewReceipts(ctx, nil) }()
	a.recordReviewReceipts(ctx, errors.New("still failed"))
	<-done
	assertReceipt(t, a, "slow_query", "failed", 0)
	old.databaseName += "other"
	old.recordReviewReceipts(ctx, nil)
	assertReceipt(t, old, "slow_query", "success", 0)
	a.eval.collectedAt = dbNow(t, a.pool)
	a.recordReviewReceipts(ctx, nil)
	assertReceipt(t, a, "slow_query", "success", 0)
}

func TestReviewReceiptsCanceledCycle(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	a.eval.evaluated("slow_query")
	a.recordReviewReceipts(ctx, nil)
	a.eval.collectedAt = dbNow(t, a.pool)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	a.recordReviewReceipts(stopped, stopped.Err())
	assertReceipt(t, a, "slow_query", "failed", 0)
}

func TestReviewReceiptsOffOrUnknownEvidence(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	a.cfg.Review.Enabled = false
	a.eval.evaluated("slow_query")
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	assertReceipt(t, a, "slow_query", "success", 0)
	_, at, finish, until := receiptTimes(t, a, "slow_query")
	a.cfg.Review.Enabled = true
	a.eval.collectedAt = time.Time{}
	a.eval.fail("slow_query")
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	a.eval = nil
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	state, next, end, expires := receiptTimes(t, a, "slow_query")
	if state != "success" || !next.Equal(at) || !finish.Equal(end) || !until.Equal(expires) {
		t.Fatalf("unknown evidence renewed or altered receipt: %s %v %v %v", state, next, end, expires)
	}
}

func TestReviewReceiptsShowWhyEvidenceIsMissing(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	a.eval.evaluated("slow_query", "index_bloat")
	a.eval.keep("index_bloat", "object")
	a.eval.fail("query_regression")
	a.eval.disabled = map[string]bool{"unused_index": true}
	a.eval.missing("learning", "checkpoint_pressure")
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for category, want := range map[string]string{
		"slow_query": "", "query_regression": "collection_failed", "index_bloat": "incomplete",
		"unused_index": "disabled", "checkpoint_pressure": "learning", "invalid_index": "unavailable",
	} {
		var got string
		err := a.pool.QueryRow(ctx, `SELECT reason FROM sage.review_producer_receipt
 WHERE database_name=$1 AND category=$2`, a.databaseName, category).Scan(&got)
		if err != nil || got != want {
			t.Errorf("%s reason %q want %q: %v", category, got, want, err)
		}
	}
}

func TestReviewReceiptsWriteError(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	a.pool.Close()
	err := a.recordReviewReceipts(ctx, nil)
	if err == nil || !strings.Contains(err.Error(), "review producer receipts") {
		t.Fatalf("write failure hidden: %v", err)
	}
}
