package analyzer

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// A time comparison can rule out a regression. It cannot by itself propose a
// statistics refresh. An absent time (zero in the cache reader) is not a fast run.
func mayRegress(p planPair) bool {
	for _, v := range []float64{p.PreviousTime, p.CurrentTime, p.PreviousCost, p.CurrentCost} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	if p.PreviousCost > 0 && math.IsInf(p.CurrentCost/p.PreviousCost, 0) {
		return false
	}
	if p.QueryID == 0 || (!p.PreviousAt.IsZero() && !p.CurrentAt.After(p.PreviousAt)) {
		return false
	}
	if p.PreviousTime == 0 || p.CurrentTime == 0 {
		return true
	}
	ratio := p.CurrentTime / p.PreviousTime
	return ratio >= 1.5 && p.CurrentTime-p.PreviousTime > 1 && !math.IsInf(ratio, 0)
}

// Keep advice based on execution time separate from the cost-based flip path.
func planAdvice(p planPair) *Finding {
	if p.PreviousTime == 0 || p.CurrentTime == 0 {
		return regressionOf(p)
	}
	if !mayRegress(p) {
		return nil
	}
	old, cur := measuredRoot(p.PreviousPlan), measuredRoot(p.CurrentPlan)
	if old.NodeType == "" || cur.NodeType == "" {
		return nil
	}
	var diff planDiffResult
	if p.PreviousCost > 0 {
		diff.CostRatio = p.CurrentCost / p.PreviousCost
	}
	diff.NewDiskSpills = walkForSpill(cur) && !walkForSpill(old)
	diff.NodeChanges = detectNodeChanges(collectNodeTypes(p.CurrentPlan),
		collectNodeTypes(p.PreviousPlan))
	ratio := p.CurrentTime / p.PreviousTime
	f := planFinding(p, &diff, severityFromCostRatio(ratio))
	changed, ok := f.Detail["plan_changed"].(bool)
	if !ok || (!changed && !diff.NewDiskSpills && (diff.CostRatio < 2 || ratio < 2)) {
		return nil
	}
	if f.Severity == "info" {
		f.Severity = "warning"
	}
	f.Title = fmt.Sprintf("Query %d took %.1fx as long (%.3f ms to %.3f ms)",
		p.QueryID, ratio, p.PreviousTime, p.CurrentTime)
	f.Detail["previous_ms"], f.Detail["current_ms"] = p.PreviousTime, p.CurrentTime
	f.Detail["time_ratio"] = ratio
	if p.PreviousCost == 0 {
		delete(f.Detail, "cost_ratio")
	}
	f.Recommendation = explainDifference(old, cur, changed, diff.NewDiskSpills)
	return f
}

func measuredRoot(raw []byte) planNodeFull {
	var plans []struct{ Plan planNodeFull }
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		return planNodeFull{}
	}
	return plans[0].Plan
}

func explainDifference(old, cur planNodeFull, changed, spilled bool) string {
	if spilled {
		return spillCheck(cur)
	}
	if cause := rowEstimateCheck(cur); cause != "" {
		return cause
	}
	if changed {
		if reason := changedOperator(old, cur); reason != "" {
			return reason
		}
		return "The plan shape changed. Compare the first changed step with the same parameters."
	}
	return "The plan shape stayed the same. Check I/O and lock waits for this execution."
}

func spillCheck(n planNodeFull) string {
	switch {
	case n.NodeType == "Sort" && n.SortSpaceType == "Disk":
		return "A sort spilled to disk. Check the sort input and test work_mem for this query only."
	case strings.Contains(n.NodeType, "Hash") && n.HashBatches > 1:
		return "The hash spilled into batches. Check the build input and test work_mem locally."
	}
	for _, child := range n.Plans {
		if step := spillCheck(child); step != "" {
			return step
		}
	}
	return ""
}

func rowEstimateCheck(n planNodeFull) string {
	if n.Loops > 0 && n.Expected > 0 && n.Rows >= n.Expected*10 {
		return fmt.Sprintf("Postgres expected %.0f rows per loop and saw %.0f. "+
			"Check statistics for this step and refresh only stale statistics.", n.Expected, n.Rows)
	}
	for _, child := range n.Plans {
		if step := rowEstimateCheck(child); step != "" {
			return step
		}
	}
	return ""
}

func changedOperator(old, cur planNodeFull) string {
	switch {
	case old.RelationName != "" && cur.RelationName != "" &&
		old.RelationName != cur.RelationName:
		return "This step reads a different input. Compare join order and filter selectivity."
	case old.NodeType != cur.NodeType:
		return operatorCheck(old.NodeType, cur.NodeType)
	case old.IndexName != "" && cur.IndexName != "" && old.IndexName != cur.IndexName:
		return "The scan uses a different index. Compare its leading columns with the query filter."
	}
	for i := 0; i < min(len(old.Plans), len(cur.Plans)); i++ {
		if step := changedOperator(old.Plans[i], cur.Plans[i]); step != "" {
			return step
		}
	}
	return ""
}

func operatorCheck(before, after string) string {
	switch {
	case after == "Seq Scan" && strings.Contains(before, "Index"):
		return "An index scan became a sequential scan. Check whether the filter fits the old index."
	case after == "Nested Loop":
		return "A nested loop replaced the earlier step. Check repeated inner scans and their index."
	case after == "Sort" || after == "Incremental Sort":
		return "This step now uses " + after + ". Check the ordering supplied by its input."
	case after == "Gather" || after == "Gather Merge":
		return "This step now uses " + after + ". Compare workers planned and launched."
	case before == "Gather" || before == "Gather Merge":
		return "A gather step was replaced here. Check parallel worker availability."
	case after == "Hash Join" || after == "Merge Join":
		return "The plan switched to a " + after + ". Compare row estimates on both join inputs."
	case after == "Index Only Scan" || after == "Index Scan" || after == "Bitmap Heap Scan":
		return "The scan switched to " + after + ". Compare rows fetched with the filter estimate."
	}
	return ""
}
