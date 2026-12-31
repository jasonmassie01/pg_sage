package analyzer

import (
	"fmt"
	"math"
	"strconv"
)

// Zero launched and zero fetches are evidence. Missing optional instrumentation
// must not look like zero, or invalidate the rest of a usable plan.
type executionCount struct {
	value   int64
	present bool
}

func (c *executionCount) UnmarshalJSON(raw []byte) error {
	n, err := strconv.ParseInt(string(raw), 10, 64)
	*c = executionCount{value: n, present: err == nil && n >= 0}
	return nil
}

// Compare corresponding operations only. Fingerprints can intentionally
// normalize partitions. A different physical input cannot establish a change
// in how the same index-only scan executed.
func executionChange(before, after *planNodeFull) string {
	if before.NodeType != after.NodeType || before.Schema != after.Schema ||
		before.RelationName != after.RelationName || before.IndexName != after.IndexName ||
		before.Alias != after.Alias || len(before.Plans) != len(after.Plans) {
		return ""
	}
	if before.Loops > 0 && after.Loops > 0 {
		switch after.NodeType {
		case "Gather", "Gather Merge":
			if change := workerShortfall(before, after); change != "" {
				return change
			}
		case "Index Only Scan":
			if change := heapChange(before, after); change != "" {
				return change
			}
		}
	}
	for i := range after.Plans {
		if change := executionChange(&before.Plans[i], &after.Plans[i]); change != "" {
			return change
		}
	}
	return ""
}

func workerShortfall(before, after *planNodeFull) string {
	for _, n := range []*planNodeFull{before, after} {
		if !n.Planned.present || !n.Launched.present || n.Launched.value > n.Planned.value {
			return ""
		}
	}
	if after.Launched.value >= before.Launched.value || after.Launched.value >= after.Planned.value {
		return ""
	}
	return fmt.Sprintf("%s launched %d of %d planned workers, down from %d of %d. "+
		"Check parallel worker availability during the slow run.", after.NodeType,
		after.Launched.value, after.Planned.value, before.Launched.value, before.Planned.value)
}

// Heap Fetches is cumulative. Actual Rows is per loop. Require a rise both in
// total fetches and per output row, so a larger result alone is not evidence.
func heapChange(before, after *planNodeFull) string {
	a, b := before.HeapFetches, after.HeapFetches
	oldRows, newRows := before.Rows*before.Loops, after.Rows*after.Loops
	if !a.present || !b.present || b.value <= a.value || oldRows <= 0 || newRows <= 0 ||
		math.IsInf(oldRows, 0) || math.IsInf(newRows, 0) ||
		float64(b.value)/newRows <= float64(a.value)/oldRows {
		return ""
	}
	return fmt.Sprintf("Index-only scan heap fetches rose from %d to %d. "+
		"Check visibility map coverage and recent vacuum activity.", a.value, b.value)
}
