package main

import (
	"slices"
	"testing"
)

// Stateless comparison of independent graph reports. No database or live worker.
func TestDeltaKeepsNewFindingsAndObsoleteExceptions(t *testing.T) {
	t.Parallel()
	head := map[string]string{"old": "source2", "new": "source3", "kept": "source4"}
	base := map[string]string{"old": "source1", "gone": "previous"}
	allow := map[string]string{"kept": "other build", "gone": "other build"}
	got := delta(head, base, allow)
	if !slices.Equal(got, []string{"source3: new", "stale entry: gone"}) {
		t.Fatalf("unexpected delta %q", got)
	}
	if got := delta(nil, nil, nil); len(got) != 0 {
		t.Fatal(got)
	}
	if got := delta(head, nil, nil); len(got) != 3 {
		t.Fatalf("missing absolute report %q", got)
	}
	if len(allow) != 2 || len(head) != 3 {
		t.Fatal("comparison mutated inputs")
	}
}
