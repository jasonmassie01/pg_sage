package analyzer

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/baseline"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/schema"
)

// The test owns both databases. Use the normal cycle input and persistence
// paths, including the real finding store. Only the poll values are scripted.
// Analyzer cycles are serialized. The trigger rejects exactly one identity.
func TestSignalContinuityDatabase(t *testing.T) {
	f := newSubscriberFixture(t)
	if err := schema.Bootstrap(context.Background(), f.sub); err != nil {
		t.Fatal(err)
	}
	// Scenarios share a database and therefore a durable collection clock.
	nextAt := subT0
	for name, test := range map[string]func(*testing.T, *signalHistory){
		"insert retry":          func(t *testing.T, h *signalHistory) { signalRetry(t, h, false) },
		"restart after failure": func(t *testing.T, h *signalHistory) { signalRetry(t, h, true) },
		"restart increment":     signalRestartIncrement,
		"disabled reset":        signalDisabledReset,
		"wait recovery":         signalWaitRecovery,
		"wait restart":          signalWaitRestart,
	} {
		t.Run(name, func(t *testing.T) {
			mustExec(t, f.sub, "DELETE FROM sage.findings")
			a := New(f.sub, phase2Config(), nil, nil, nil, nil, nil, noopLog)
			d := &alertingDispatcher{}
			a.WithDispatcher(d)
			a.WithDatabaseName("orders")
			h := &signalHistory{a: a, d: d, at: nextAt}
			defer func() { nextAt = h.at }()
			// Empty catalog disassociates the preceding scenario's OIDs.
			h.readCounters(t)
			test(t, h)
		})
	}
}

func (h *signalHistory) attempt(t *testing.T, subs ...collector.SubscriptionInfo) error {
	t.Helper()
	a := h.a
	cur := subSnap(h.at, subs...)
	if !a.claimFreshSnapshot(cur) {
		t.Fatal("duplicate fixture clock")
	}
	ctx := context.Background()
	a.eval = newCycleEval()
	a.loadCycleInputs(ctx, cur)
	var ff []Finding
	for _, f := range a.runSnapshotRules(cur, h.prev, false) {
		if f.Category == "subscription_errors" {
			ff = append(ff, f)
		}
	}
	cats := map[string]bool{}
	if a.eval.resolvable(ff)["subscription_errors"] {
		cats["subscription_errors"] = true
	}
	h.at = h.at.Add(time.Minute)
	h.prev = cur
	return a.finalizeCycle(ctx, ff, cats)
}

func (h *signalHistory) readCounters(t *testing.T, subs ...collector.SubscriptionInfo) {
	t.Helper()
	if err := h.attempt(t, subs...); err != nil {
		t.Fatal(err)
	}
}

func signalRetry(t *testing.T, h *signalHistory, restart bool) {
	left, right := signalSub(t, "orders", 51, 0), signalSub(t, "shipping", 52, 0)
	left.SyncErrorCount = nil
	left.SyncTableErrorCount, left.SyncSeqErrorCount = i64(0), i64(0)
	h.readCounters(t, left, right)
	if h.d.count() != 0 {
		t.Fatal("baseline paged")
	}
	mustExec(t, h.a.pool, `CREATE OR REPLACE FUNCTION public.reject_one_signal() RETURNS trigger
        LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'signal insert rejected'; END $$;
        CREATE TRIGGER reject_one_signal BEFORE INSERT ON sage.findings
        FOR EACH ROW WHEN (NEW.object_identifier='subscription-oid:51')
        EXECUTE FUNCTION public.reject_one_signal()`)
	left.SyncSeqErrorCount, right.ApplyErrorCount = i64(1), i64(2)
	err := h.attempt(t, left, right)
	mustExec(t, h.a.pool, `DROP TRIGGER reject_one_signal ON sage.findings;
        DROP FUNCTION public.reject_one_signal()`)
	if err == nil || !strings.Contains(err.Error(), "signal insert rejected") || h.d.count() != 1 ||
		h.d.events[0].Data["object"] != "subscription-oid:52" {
		t.Fatalf("partial insert: err=%v pages=%+v", err, h.d.events)
	}
	if restart {
		restartSignalAnalyzer(h)
	}
	h.readCounters(t, left, right)
	assertSignalDelta(t, h, "subscription-oid:51", "sync_seq_error_count_delta", 1, 1, "open")
	assertSignalDelta(t, h, "subscription-oid:52", "apply_error_count_delta", 2, 1, "resolved")
	opened := map[string]int{}
	for _, event := range h.d.events {
		if !event.Resolve {
			opened[event.DedupKey]++
		}
	}
	if len(opened) != 2 {
		t.Errorf("missing independent alert: %+v", h.d.events)
	}
	for key, n := range opened {
		if n != 1 {
			t.Errorf("duplicate opening %s x%d", key, n)
		}
	}
	restartSignalAnalyzer(h)
	h.readCounters(t, left, right)
	assertSignalDelta(t, h, "subscription-oid:51", "sync_seq_error_count_delta", 1, 1, "resolved")
	if h.d.count() != 4 {
		t.Fatalf("wanted one opening and one closure per OID: %+v", h.d.events)
	}
}

func assertSignalDelta(t *testing.T, h *signalHistory, key, field string,
	delta, count int, want string) {
	t.Helper()
	var got, n int
	var status string
	err := h.a.pool.QueryRow(context.Background(), `SELECT (detail->>$2::text)::int,
        occurrence_count,status FROM sage.findings WHERE object_identifier=$1
        AND category='subscription_errors'`, key, field).Scan(&got, &n, &status)
	if err != nil || got != delta || n != count || status != want {
		t.Errorf("%s: %s=%d n=%d status=%q error=%v", key, field, got, n, status, err)
	}
}

func signalRestartIncrement(t *testing.T, h *signalHistory) {
	s := signalSub(t, "orders", 53, 0)
	h.readCounters(t, s)
	s.ApplyErrorCount = i64(1)
	h.readCounters(t, s)
	restartSignalAnalyzer(h)
	s.ApplyErrorCount = i64(2)
	h.readCounters(t, s)
	assertSignalDelta(t, h, "subscription-oid:53", "apply_error_count_delta", 1, 2, "open")
	if h.d.count() != 1 {
		t.Errorf("repeat on one incident must not repage: %v", h.d.events)
	}
	h.readCounters(t, s)
	assertSignalDelta(t, h, "subscription-oid:53", "apply_error_count_delta", 1, 2, "resolved")
	if h.d.count() != 2 || !h.d.events[1].Resolve {
		t.Errorf("missing recovery: %v", h.d.events)
	}
}

func signalDisabledReset(t *testing.T, h *signalHistory) {
	s := signalCritical(t, 54)
	paused := signalCritical(t, 55)
	paused.Name, paused.ApplyErrorCount = "paused", i64(0)
	h.readCounters(t, s, paused)
	got := h.a.LatestFindings()
	if len(got) != 1 || got[0].ObjectIdentifier != "subscription-oid:54" {
		t.Fatalf("initial alert %v", got)
	}
	f := got[0]
	row := signalStampOf(t, h, f)
	s.ApplyErrorCount, s.StatsReset = i64(0), timePtr(h.at)
	h.readCounters(t, s, paused)
	assertSignalHold(t, h, f, row)
	restartSignalAnalyzer(h)
	h.readCounters(t, s, paused)
	assertSignalHold(t, h, f, row)
	s.Enabled, s.WorkerPID, s.LastMsgReceiptTime = true, i32(77), timePtr(h.at)
	h.readCounters(t, s, paused)
	assertSignalRecovery(t, h, row)
}

func signalAnomaly(t *testing.T, h *signalHistory, f *fakeBaselines) *Analyzer {
	t.Helper()
	a := anomalyAnalyzer(t, f)
	a.pool = h.a.pool
	a.WithDispatcher(h.d)
	return a
}

const waitSeries = "wait_sessions:Buffer"

func observeWaitSeries(t *testing.T, a *Analyzer, at time.Time, n int, partial, want bool) {
	t.Helper()
	cur, prev := snapPair(at)
	class := "Buffer"
	for i := 0; i < n; i++ {
		cur.Locks = append(cur.Locks, collector.LockInfo{PID: 700 + i, WaitEventType: &class})
	}
	if partial {
		cur.LocksDropped = 1
	}
	got := runAnomalyCycle(a, cur, prev)
	if err := a.finalizeCycle(context.Background(), got, a.eval.resolvable(got)); err != nil {
		t.Fatal(err)
	}
	open := countFindingRows(t, a.pool, CategoryWorkloadAnomaly, waitSeries, "open")
	if (open == 1) != want {
		t.Errorf("at=%v waiters=%d partial=%v open=%d want=%v", at, n, partial, open, want)
	}
}

func openSignalAnomaly(t *testing.T, h *signalHistory) (*Analyzer, *fakeBaselines) {
	t.Helper()
	f := newFakeBaselines()
	f.seed("orders", baseline.Key{Metric: MetricWaitSessions, Key: "Buffer"}, 33, 1, 1, 1, 1)
	a := signalAnomaly(t, h, f)
	observeWaitSeries(t, a, tuesday0900, 30, false, false)
	observeWaitSeries(t, a, tuesday0900.Add(time.Minute), 30, false, true)
	if h.d.count() != 1 {
		t.Fatalf("initial anomaly alerts: %v", h.d.events)
	}
	return a, f
}

func signalWaitRecovery(t *testing.T, h *signalHistory) {
	a, _ := openSignalAnomaly(t, h)
	observeWaitSeries(t, a, tuesday0900.Add(2*time.Minute), 0, false, true)
	observeWaitSeries(t, a, tuesday0900.Add(3*time.Minute), 0, true, true)
	observeWaitSeries(t, a, tuesday0900.Add(4*time.Minute), 0, false, true)
	if h.d.count() != 1 {
		t.Errorf("early recovery across a gap: %v", h.d.events)
	}
	observeWaitSeries(t, a, tuesday0900.Add(5*time.Minute), 0, false, false)
	if h.d.count() != 2 || !h.d.events[1].Resolve {
		t.Errorf("missing recovery: %v", h.d.events)
	}
}

func signalWaitRestart(t *testing.T, h *signalHistory) {
	_, f := openSignalAnomaly(t, h)
	a := signalAnomaly(t, h, f)
	at := tuesday0900.Add(time.Hour)
	observeWaitSeries(t, a, at, 30, true, true)
	observeWaitSeries(t, a, at.Add(time.Minute), 30, false, true)
	f.seed("orders", baseline.Key{Metric: MetricWaitSessions, Key: "Buffer"}, 34, 1, 1, 1, 1)
	observeWaitSeries(t, a, at.Add(2*time.Minute), 0, false, true)
	if h.d.count() != 1 {
		t.Errorf("learning or first quiet interval resolved: %v", h.d.events)
	}
	observeWaitSeries(t, a, at.Add(3*time.Minute), 0, false, false)
	if h.d.count() != 2 || !h.d.events[1].Resolve {
		t.Errorf("missing recovery: %v", h.d.events)
	}
}
