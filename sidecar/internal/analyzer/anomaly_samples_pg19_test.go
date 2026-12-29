package analyzer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// workloadSamples receives one lock graph per cycle. Its distinct session count
// should be independent of wait mode and preserve the class reported by the server.
func TestPG19BufferWaitClass(t *testing.T) {
	cur, prev := snapPair(tuesday0900)
	class, old, lw, invalid := "Buffer", "BufferPin", "LWLock", "BufferFuture"
	cur.Locks = []collector.LockInfo{
		{PID: 1, WaitEventType: &class}, {PID: 1, WaitEventType: &class},
		{PID: 2, WaitEventType: &class}, {PID: 3, WaitEventType: &old},
		{PID: 4, WaitEventType: &lw}, {PID: 5, WaitEventType: &invalid}, {PID: 6},
	}
	check := func(want float64) {
		t.Helper()
		values := map[string]float64{}
		for _, s := range workloadSamples(cur, prev, 5, 500).samples {
			if s.Key.Metric == MetricWaitSessions {
				values[s.Key.Key] = s.Value
			}
		}
		if n, ok := values[class]; !ok || n != want {
			t.Errorf("Buffer sample = %v (present %v), want %v", n, ok, want)
		}
		if _, ok := values[invalid]; ok {
			t.Error("unknown wait class created a new baseline")
		}
		if want != 0 && (values[old] != 1 || values[lw] != 1) {
			t.Errorf("older wait class counts changed: %v", values)
		}
	}
	check(2)
	cur.Locks = nil
	check(0)
	cur.Unavailable = map[string]string{"locks": "permission denied"}
	for _, s := range workloadSamples(cur, prev, 5, 500).samples {
		if s.Key.Metric == MetricWaitSessions {
			t.Errorf("unknown wait class data became an idle reading: %+v", s)
		}
	}
}
