package analyzer

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/baseline"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Preserve read time in serialized observations. Comparisons must use server time
// at subscription collection, independent of collector latency or sidecar clock skew.
func signalReadAt(t *testing.T, s collector.SubscriptionInfo,
	at time.Time) collector.SubscriptionInfo {
	t.Helper()
	data, err := json.Marshal(map[string]time.Time{"read_at": at})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSignalStateSubscriptionReadClock(t *testing.T) {
	at := subT0.Add(20 * time.Millisecond)
	for _, tc := range []struct {
		label       string
		stamp, read time.Time
		n           int
		held        bool
	}{
		{"in cycle receipt", subT0.Add(10 * time.Millisecond), at, 0, false},
		{"subsequent recovery", subT0.Add(18 * time.Millisecond), at, 0, false},
		{"true future", at.Add(time.Millisecond), at, 0, true},
		{"age at limit", at.Add(-5 * time.Minute), at, 1, false},
		{"database behind", subT0.Add(-time.Hour - time.Second), subT0.Add(-time.Hour), 0, false},
		{"database ahead", subT0.Add(time.Hour), subT0.Add(2 * time.Hour), 1, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			s := signalReadAt(t, liveSub("orders", 0), tc.read)
			s.LastMsgReceiptTime = timePtr(tc.stamp)
			a := slotHoldAnalyzer(&slotTestClock{now: subT0})
			ok, kept, n := subCycle(a, subSnap(subT0, s), nil, "subscription_lag")
			if !ok || n != tc.n || (len(kept) > 0) != tc.held {
				t.Fatalf("evaluated=%v held=%v warnings=%d, want held=%v n=%d",
					ok, kept, n, tc.held, tc.n)
			}
		})
	}
}

func TestSignalStateProgressWindowFollowsReadClock(t *testing.T) {
	prevLSN, curLSN := "0/FF", "0/100"
	old, cur := liveSub("orders", 0), liveSub("orders", 0)
	old.ReceivedLSN, cur.ReceivedLSN = &prevLSN, &curLSN
	cur.LastMsgReceiptTime = timePtr(subT0.Add(-10 * time.Minute))
	cur = signalReadAt(t, cur, subT0)
	for _, gap := range []time.Duration{0, -time.Minute, 6 * time.Minute} {
		prior := signalReadAt(t, old, subT0.Add(-gap))
		before := subSnap(subT0.Add(-time.Minute), prior)
		got := lagFindings(subSnap(subT0, cur), before, phase2Config())
		if len(got) != 1 || got[0].Detail["lag_seconds"] != float64(600) {
			t.Errorf("database read gap %s: stale receipt hidden by WAL progress: %+v", gap, got)
		}
	}
}

// A capped lock graph is partial even after restart when no anomaly tracker survives.
func TestSignalStateCappedGraphDoesNotTeachRecovery(t *testing.T) {
	f := newFakeBaselines()
	k := baseline.Key{Metric: MetricWaitSessions, Key: "Buffer"}
	f.seed("orders", k, 33, 1, 1, 1, 1)
	a := anomalyAnalyzer(t, f)
	cur, prev := snapPair(tuesday0900)
	cur.Locks = make([]collector.LockInfo, 200)
	cur.LocksDropped = 1
	got := runAnomalyCycle(a, cur, prev)
	if len(got) != 0 || !a.eval.kept(CategoryWorkloadAnomaly)["wait_sessions:Buffer"] {
		t.Errorf("partial graph: findings=%v, held=%v", got, a.eval.kept(CategoryWorkloadAnomaly))
	}
	gauge := false
	for _, s := range f.lastSamples() {
		if s.Key.Metric == MetricWaitSessions {
			t.Errorf("trained incomplete wait graph: %v", s)
		}
		if s.Key.Metric == MetricActiveBackends && s.Value == 3 {
			gauge = true
		}
	}
	if !gauge {
		t.Fatal("valid independent gauges must still train")
	}
	cur.LocksDropped = 0
	runAnomalyCycle(a, cur, prev)
	if a.eval.kept(CategoryWorkloadAnomaly)["wait_sessions:Buffer"] {
		t.Error("complete quiet graph must allow recovery")
	}
	for _, s := range f.lastSamples() {
		if s.Key == k && s.Value == 0 {
			return
		}
	}
	t.Fatal("missing measured zero on a complete quiet graph")
}
