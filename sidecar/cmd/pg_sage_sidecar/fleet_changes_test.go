package main

import (
	"errors"
	"testing"
)

// The fake isolates a partial protocol result. A real view is exercised in schema.
func TestFindingCountsKeepPendingSeparateAndRejectPartialScans(t *testing.T) {
	q := &fakeIncidentQuerier{rows: &fakeIncidentRows{sev: []string{"pending_changes", "critical"},
		cnt: []int{3, 1}}}
	got, err := readFindingCounts(t.Context(), q)
	if err != nil || got.pending != 3 || got.open != 1 || got.critical != 1 {
		t.Fatal(got, err)
	}
	lost := errors.New("could not read decisions")
	q.rows = &fakeIncidentRows{sev: []string{"critical"}, cnt: []int{1}, rowsErr: lost}
	got, err = readFindingCounts(t.Context(), q)
	if !errors.Is(err, lost) || got.open != 0 {
		t.Fatal("partial snapshot accepted", got, err)
	}
}
