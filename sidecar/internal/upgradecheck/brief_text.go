package upgradecheck

import "slices"

const verifyIndexResults = "Compare indexed results with a heap scan on the upgraded copy. " +
	"Include rows omitted by partial predicates. Rehearse repairs and verify again."

func textReviewAdvice(kind string) string {
	switch kind {
	case "partial index":
		return "Compare index membership against a heap scan on the upgraded copy."
	case "materialized view":
		return "Compare stored rows with the defining query on an upgraded copy before refreshing."
	case "generated column":
		return "Compare stored values with the generation expression on an upgraded copy."
	default:
		return verifyIndexResults
	}
}

// Legacy text-only recommendations had no table or collation evidence.
// Incomplete inventories may hide overlap with a text risk.
func (re ReindexSection) manualIndex(item ReindexStep) bool {
	return item.Action != ReindexAction || item.Table == "" ||
		re.AtLeast || re.State != SectionKnown
}

func (re ReindexSection) needsOperator() bool {
	return re.StoredTotal > 0 || re.ReviewTotal > 0 || re.AtLeast || re.Total > len(re.Items) ||
		re.State == SectionUnknown || slices.ContainsFunc(re.Items, re.manualIndex)
}
