package analyzer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// A different session prevents checkpoint writes in a database owned only
// by this test. The rest of the finding batch must retain its own budget.
func TestSignalContinuityObservationBudget(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "signal_budget"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	cfg := phase2Config()
	cfg.Safety.QueryTimeoutMs = 120
	a := New(pool, cfg, nil, nil, nil, nil, nil, noopLog)
	a.WithDatabaseName("orders")
	h := &signalHistory{a: a, d: &alertingDispatcher{}, at: subT0}
	var subs []collector.SubscriptionInfo
	for oid := uint32(81); oid <= 88; oid++ {
		subs = append(subs, signalSub(t, fmt.Sprintf("orders_%d", oid), oid, 0))
	}
	interruptCheckpoint(t, h, "quiet", subs, 0)
	h.readCounters(t, subs...)
	for i := range subs {
		subs[i].ApplyErrorCount = i64(1)
	}
	interruptCheckpoint(t, h, "active", subs, len(subs))
	h.readCounters(t, subs...)
	for _, s := range subs {
		assertSignalDelta(t, h, subscriptionKey(s), "apply_error_count_delta", 1, 1, "open")
	}
	h.readCounters(t, subs...)
	for _, s := range subs {
		assertSignalDelta(t, h, subscriptionKey(s), "apply_error_count_delta", 1, 1, "resolved")
	}
}

func interruptCheckpoint(t *testing.T, h *signalHistory, label string,
	subs []collector.SubscriptionInfo, n int) {
	t.Helper()
	a, ctx := h.a, context.Background()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Error(err)
		}
	}()
	const lock = "LOCK TABLE sage.subscription_observation IN SHARE MODE NOWAIT"
	if _, err := tx.Exec(ctx, lock); err != nil {
		t.Fatal(err)
	}
	cur := subSnap(h.at, subs...)
	h.at = h.at.Add(time.Minute)
	a.eval = newCycleEval()
	a.loadCycleInputs(ctx, cur)
	var findings []Finding
	for _, f := range a.runSnapshotRules(cur, h.prev, false) {
		if f.Category == "subscription_errors" {
			findings = append(findings, f)
		}
	}
	if !a.eval.resolvable(findings)["subscription_errors"] || len(findings) != n {
		t.Fatalf("%s could not read the unlocked predecessor: %+v", label, findings)
	}
	findings = append(findings, Finding{Category: "budget_control", ObjectIdentifier: label,
		ObjectType: "database", Severity: "info", Title: "Independent finding"})
	guard, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, writeErr, filterErr := a.persistFindings(guard, findings)
	took := time.Since(start)
	if writeErr == nil || !strings.Contains(writeErr.Error(), "subscription") ||
		filterErr != nil || guard.Err() != nil || took > 500*time.Millisecond {
		t.Errorf("%s exceeded or hid a 120ms budget: %v, %v, %v", label, took, writeErr, filterErr)
	}
	if countFindingRows(t, a.pool, "budget_control", label, "open") != 1 {
		t.Errorf("%s lock blocked an unrelated finding", label)
	}
}
