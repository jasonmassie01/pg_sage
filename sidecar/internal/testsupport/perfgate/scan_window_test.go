package perfgate

import "testing"

// Delta reads two immutable samples. Database integration runs separately in
// TestPerfGate. The inputs here isolate scan timing from asynchronous stats flushes.
func TestSequentialScanTracksRowsAtBothEndsOfTheWindow(t *testing.T) {
	const name = "sage.growing"
	b := DefaultBudgets()
	n := b.SeqScanMinRows + 1
	cases := []struct {
		name          string
		before, after TableStat
		rows          int64
	}{
		{"zero", TableStat{}, TableStat{}, 0},
		{"seed after empty scan", TableStat{}, TableStat{SeqScan: 2, Written: n, LiveRows: n}, 0},
		{"read after seed", TableStat{}, TableStat{
			SeqScan: 2, SeqTupRead: 1, Written: n, LiveRows: n}, n},
		{"unknown growth", TableStat{}, TableStat{SeqScan: 1, LiveRows: n}, n},
		{"pre-existing", TableStat{LiveRows: n}, TableStat{SeqScan: 1, LiveRows: n}, n},
		{"removed after scan", TableStat{LiveRows: n}, TableStat{SeqScan: 1}, n},
		{"old scan only", TableStat{SeqScan: 1, LiveRows: n}, TableStat{SeqScan: 1}, 0},
		{"counter reset", TableStat{SeqTupRead: 4}, TableStat{
			SeqScan: 1, Written: n, LiveRows: n}, n},
		{"at threshold", TableStat{LiveRows: n - 1}, TableStat{SeqScan: 1}, n - 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := TableStats{name: tc.after}.Delta(TableStats{name: tc.before})
			if len(d) != 1 || d[0].ScannedRelationRows != tc.rows ||
				d[0].SeqScans != tc.after.SeqScan-tc.before.SeqScan ||
				d[0].SeqTupRead != tc.after.SeqTupRead-tc.before.SeqTupRead {
				t.Fatalf("delta = %+v, want scan size %d and exact raw counters", d, tc.rows)
			}
			got := seqScanOffenders(Phase{Tables: d}, b)
			if (len(got) == 1) != (tc.rows > b.SeqScanMinRows) {
				t.Fatalf("offenders = %+v for %d rows", got, tc.rows)
			}
		})
	}
}

func TestSequentialScanWithoutPriorReadingIsNotExempt(t *testing.T) {
	const name = "sage.unobserved"
	n := DefaultBudgets().SeqScanMinRows + 1
	after := TableStats{name: {LiveRows: n, SeqScan: 1, Written: n}}
	d := after.Delta(nil)
	if len(d) != 1 || d[0].ScannedRelationRows != n {
		t.Fatalf("new relation must retain its observed size, got %+v", d)
	}
}
