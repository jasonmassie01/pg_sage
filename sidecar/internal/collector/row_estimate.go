package collector

import "math"

// Rows combines two independent observations. A statistics reset can
// clear n_live_tup on a populated table. A large relation without either
// estimate needs fresh statistics, never an inference that it is empty.
func (t TableStats) Rows() (int64, bool) {
	if math.IsNaN(t.RelTuples) || math.IsInf(t.RelTuples, 0) ||
		t.RelTuples >= float64(math.MaxInt64) {
		return 0, false
	}
	rows := max(int64(t.RelTuples), t.NLiveTup, 0)
	return rows, rows > 0 || t.RelPages < 1000
}

// DeadShareBase guards against resets while avoiding double counting
// tuples already included in the catalog estimate.
func (t TableStats) DeadShareBase() int64 {
	return max(t.NLiveTup+t.NDeadTup, int64(t.RelTuples))
}
