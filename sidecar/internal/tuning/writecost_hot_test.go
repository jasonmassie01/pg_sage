package tuning

import "testing"

// Deterministic arithmetic has no I/O or mutation.
func TestDisplacedHOT(t *testing.T) {
	in := WriteCostInput{UpdatesPerSec: 4000, HotUpdatesPerSec: 1776, Indexes: 2,
		EntryBytes: 32, ChangedFraction: 1}
	cost := EstimateWriteCost(in)
	if cost.AdditionalWritesPerSec != 7552 || cost.NewIndexWritesPerSec != 4000 {
		t.Fatalf("changed key %#v", cost)
	}
	in.ChangedFraction = 0
	cost = EstimateWriteCost(in)
	if cost.AdditionalWritesPerSec != 2224 {
		t.Fatalf("unchanged key %#v", cost)
	}
	in.ChangedFraction = 10
	cost = EstimateWriteCost(in)
	if cost.AdditionalWritesPerSec != 7552 {
		t.Fatal("fraction not bounded")
	}
}
