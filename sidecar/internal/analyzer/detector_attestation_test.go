package analyzer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type fixedCoverage Coverage

func (f *fixedCoverage) ReviewCoverage() Coverage { return Coverage(*f) }

// attestingDetector is a supplemental detector that evaluates less often
// than the cycle and attests its last run (as the upgrade monitor does).
type attestingDetector struct{ fixedCoverage }

func (*attestingDetector) Detect(context.Context) ([]Finding, error) { return nil, nil }

func receiptCount(t *testing.T, a *Analyzer, category string) int {
	t.Helper()
	var n int
	err := a.pool.QueryRow(context.Background(), `SELECT count(*)
 FROM sage.review_producer_receipt WHERE database_name=$1 AND category=$2`,
		a.databaseName, category).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func seedReceipt(t *testing.T, a *Analyzer, category string, started time.Time) {
	t.Helper()
	_, err := a.pool.Exec(context.Background(), `INSERT INTO sage.review_producer_receipt
 (database_name,category,version,state,started_at,finished_at,expires_at,uncovered)
 VALUES ($1,$2,'cycle/1','unavailable',$3::timestamptz,$3,$3::timestamptz+interval '1 hour',0)`,
		a.databaseName, category, started)
	if err != nil {
		t.Fatal(err)
	}
}

func receiptTimes(t *testing.T, a *Analyzer, category string) (state string,
	started, finished, expires time.Time) {
	t.Helper()
	err := a.pool.QueryRow(context.Background(), `SELECT state,started_at,finished_at,expires_at
 FROM sage.review_producer_receipt WHERE database_name=$1 AND category=$2`,
		a.databaseName, category).Scan(&state, &started, &finished, &expires)
	if err != nil {
		t.Fatalf("%s receipt: %v", category, err)
	}
	return state, started, finished, expires
}

// evidence-analysis-04: the cycle must not write "unavailable" for
// categories whose producer never reports through it, which blamed that
// producer. Preserve their independent observations. Prune only retired names.
func TestReviewReceiptsSkipNonparticipatingProducers(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	older := a.eval.collectedAt.Add(-time.Minute)
	for _, c := range []string{"migration_safety", "backup_stale", "slow_query", "retired"} {
		seedReceipt(t, a, c, older)
	}
	seedReceipt(t, a, "pitr_window_below_policy", a.eval.collectedAt.Add(time.Second))
	a.eval.evaluated("slow_query", "upgrade_readiness")
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"migration_safety", "backup_stale"} {
		state, started, _, _ := receiptTimes(t, a, c)
		if state != "unavailable" || !started.Equal(older) {
			t.Fatalf("independent %s changed to %s at %v", c, state, started)
		}
	}
	for _, c := range []string{"retired", "instance_rightsize", "backup_retention_below_policy"} {
		if n := receiptCount(t, a, c); n != 0 {
			t.Fatalf("%s: %d receipts for a producer outside the cycle", c, n)
		}
	}
	if receiptCount(t, a, "pitr_window_below_policy") != 1 {
		t.Fatal("an older cycle deleted a newer receipt")
	}
	assertReceipt(t, a, "slow_query", "success", 0)
	assertReceipt(t, a, "invalid_index", "unavailable", 0)
	assertReceipt(t, a, "wal_tuning", "disabled", 0)
	assertReceipt(t, a, "upgrade_readiness", "success", 0)
}

// review-rest-01: an attestor's coverage is written with its own time,
// at least the cycle's lifetime, and only for categories it owns.
func TestReviewReceiptsAttestedCoverage(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	a.cfg.Analyzer.IntervalSeconds = 1
	cycleTTL := 3 * time.Second
	at := a.eval.collectedAt.Add(-2 * time.Minute).Truncate(time.Microsecond)
	mig := &fixedCoverage{Producer: "migration", Categories: []string{"migration_safety"},
		State: CoverageSuccess, At: at, TTL: time.Second}
	a.WithCoverageAttestor(mig)
	a.WithCoverageAttestor(&fixedCoverage{Producer: "upgradecheck",
		Categories: []string{"backup_stale"}, State: CoverageSuccess, At: at})
	a.WithCoverageAttestor(&fixedCoverage{Producer: "cost",
		Categories: []string{"instance_rightsize"}})
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	state, started, _, expires := receiptTimes(t, a, "migration_safety")
	if state != "success" || !started.Equal(at) || expires.Sub(started) != cycleTTL {
		t.Fatalf("attested receipt %s started=%v expires=%v", state, started, expires)
	}
	if receiptCount(t, a, "backup_stale") != 0 || receiptCount(t, a, "instance_rightsize") != 0 {
		t.Fatal("a foreign or empty attestation wrote a receipt")
	}
	mig.State, mig.At = CoverageFailed, at.Add(time.Minute)
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if state, _, _, _ := receiptTimes(t, a, "migration_safety"); state != "failed" {
		t.Fatalf("failed poll recorded as %s", state)
	}
	a.attestors = nil
	a.WithCoverageAttestor(DisabledCoverage("migration", "migration_safety"))
	a.eval.collectedAt = a.eval.collectedAt.Add(30 * time.Second)
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if state, started, _, _ := receiptTimes(t, a, "migration_safety"); state != "disabled" ||
		!started.Equal(a.eval.collectedAt) {
		t.Fatalf("disabled producer recorded as %s at %v", state, started)
	}
}

// review-rest-V01: a supplemental detector that is not due this cycle
// keeps its last run's receipt instead of downgrading it.
func TestReviewReceiptsKeepAttestedDetectorBetweenRuns(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	lastRun := a.eval.collectedAt.Truncate(time.Microsecond)
	det := &attestingDetector{fixedCoverage{Producer: "upgradecheck",
		Categories: []string{"upgrade_readiness"}, State: CoverageSuccess, At: lastRun,
		TTL: 26 * time.Hour}}
	a.WithSupplementalDetector(det)
	a.eval.evaluated("upgrade_readiness")
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	a.eval = newCycleEval()
	a.eval.collectedAt = dbNow(t, a.pool)
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	state, started, _, expires := receiptTimes(t, a, "upgrade_readiness")
	if state != "success" || !started.Equal(lastRun) || expires.Sub(started) != 26*time.Hour {
		t.Fatalf("receipt between daily runs: %s started=%v expires=%v",
			state, started, expires)
	}
}

// review-rest-V01 repair: a cycle that ran the attesting detector and then
// failed (say, the detector's finding was not stored) writes failed; the
// next cycle, where the detector is not due, must not restore the same
// run's success, which the detector stamped after the snapshot.
func TestReviewReceiptsFailedCycleOverrulesItsAttestation(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	detected := a.eval.collectedAt.Add(2 * time.Second).Truncate(time.Microsecond)
	a.WithSupplementalDetector(&attestingDetector{fixedCoverage{Producer: "upgradecheck",
		Categories: []string{"upgrade_readiness"}, State: CoverageSuccess, At: detected,
		TTL: 26 * time.Hour}})
	a.eval.evaluated("upgrade_readiness")
	if err := a.recordReviewReceipts(ctx, fmt.Errorf("store upgrade finding")); err != nil {
		t.Fatal(err)
	}
	if state, _, _, _ := receiptTimes(t, a, "upgrade_readiness"); state != "failed" {
		t.Fatalf("failed cycle recorded as %s", state)
	}
	a.eval = newCycleEval()
	a.eval.collectedAt = dbNow(t, a.pool)
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if state, started, _, _ := receiptTimes(t, a, "upgrade_readiness"); state != "failed" {
		t.Fatalf("the failed cycle's own attestation restored %s at %v", state, started)
	}
}

// cross-concurrency-05: a sidecar clock slightly ahead of the database
// must not fail every receipt; a large lead still fails, and is logged.
func TestReviewReceiptsTolerateSmallClockSkew(t *testing.T) {
	a, ctx := receiptAnalyzer(t)
	var logged []string
	a.logFn = func(_, format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}
	a.eval.evaluated("slow_query")
	a.eval.collectedAt = dbNow(t, a.pool).Add(10 * time.Second)
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	state, started, finished, _ := receiptTimes(t, a, "slow_query")
	if state != "success" || started.After(finished) || len(logged) != 0 {
		t.Fatalf("10s skew: %s started=%v finished=%v logs=%q", state, started, finished, logged)
	}
	a.eval.collectedAt = dbNow(t, a.pool).Add(10 * time.Minute)
	if err := a.recordReviewReceipts(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if state, _, _, _ := receiptTimes(t, a, "slow_query"); state != "failed" {
		t.Fatalf("10m skew recorded as %s", state)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "ahead of the database") {
		t.Fatalf("skew not logged: %q", logged)
	}
}
