package analyzer

import "slices"

// Keep the raw JSON inputs of the original unit tests. Production callers
// read these fields together from one inspection.
func collectNodeTypes(raw []byte) []nodeEntry { return inspectPlan(raw).nodes }
func buildPlanSummary(raw []byte) string {
	facts := inspectPlan(raw)
	return facts.summary()
}
func hasDiskSpill(raw []byte) bool { return len(inspectPlan(raw).spills) > 0 }

func hasDiskSpillForNode(kind string, raw []byte) bool {
	return kind == "Sort" && slices.Contains(inspectPlan(raw).spills, kind)
}
