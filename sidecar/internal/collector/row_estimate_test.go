package collector

import "testing"

// TableStats.Rows is pure. Catalog rows are exercised by the collector integration suite.
func TestEstimateAfterCountersRestart(t *testing.T) {
	for _, tc := range []struct {
		live, pages, want int64
		rel               float64
		known             bool
	}{
		{393261, 5000, 393261, 390000, true}, {0, 5000, 393261, 393261, true},
		{0, 1000, 0, -1, false}, {0, 999, 0, 0, true}, {0, 1000, 0, 0, false},
		{0, 0, 0, -1, true},
	} {
		tab := TableStats{NLiveTup: tc.live, RelPages: tc.pages, RelTuples: tc.rel}
		if n, known := tab.Rows(); n != tc.want || known != tc.known {
			t.Errorf("sample %+v => %d,%v", tc, n, known)
		}
	}
}
