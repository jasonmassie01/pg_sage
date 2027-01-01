package upgradecheck

import (
	"cmp"
	"fmt"
	"slices"
)

const verifyIndexResults = "Compare indexed results with a heap scan on the upgraded copy. " +
	"Include rows omitted by partial predicates. Rehearse repairs and verify again."

func textReviewAdvice(kind string) string {
	switch kind {
	case "partial index":
		return "Compare index membership against a heap scan on the upgraded copy."
	case "materialized view":
		return "On an upgraded copy, check upstream materialized views first. " +
			"Compare each view with its defining query using freshly computed inputs."
	case "partition key":
		return "On an upgraded copy, compare query results with partition pruning on and off. " +
			"Verify row routing before cutover."
	case "generated column":
		return "Compare stored values with the generation expression on an upgraded copy."
	default:
		return verifyIndexResults
	}
}

// New briefs explicitly mark unsupported shapes for review. Historical
// entries without key evidence need a complete inventory and an independent
// live proof. No missing sample can turn a dependency into a rebuild.
func (re ReindexSection) manualIndex(item ReindexStep) bool {
	if item.Action != ReindexAction || item.Index == "" || item.Table == "" ||
		re.SQLState != "" || (re.State != SectionKnown && re.State != SectionUnknown) {
		return true
	}
	if item.PlainTextKey == "" {
		if re.AtLeast || re.Total > len(re.Items) || re.ReviewTotal > len(re.Review) ||
			re.DriftTotal > len(re.Drift) || re.StoredTotal > len(re.Stored) ||
			(re.State != SectionKnown && !re.InventoryComplete) {
			return true
		}
	} else if len(item.Collations) != 1 || item.Collations[0] == "" {
		return true
	}
	return slices.ContainsFunc(re.Review, func(candidate TextReview) bool {
		return candidate.Name == item.Index
	})
}

func (re ReindexSection) needsOperator() bool {
	return re.DriftTotal > 0 || re.StoredTotal > 0 || re.ReviewTotal > 0 ||
		re.AtLeast || re.Total > len(re.Items) || re.State == SectionUnknown ||
		slices.ContainsFunc(re.Items, re.manualIndex)
}

// Use a qualified collation name to distinguish different schemas. Keep the
// original raw name alongside it in U5 for compatibility with earlier reports.
func (re *ReindexSection) addDrift(c Check) {
	for _, r := range c.Rows {
		if r["kind"] != "collation" && r["kind"] != "database" {
			continue
		}
		name := r["qualified"]
		if name == "" {
			name = r["name"]
		}
		re.Drift = append(re.Drift, CollationDrift{Kind: r["kind"], Name: name,
			Recorded: r["recorded"], Actual: cmp.Or(r["actual"], "unavailable")})
	}
	re.DriftTotal = max(len(re.Drift), c.Totals["database"]+c.Totals["collation"])
}

func (d CollationDrift) description() string {
	return fmt.Sprintf("%s %s (recorded %s, actual %s)", d.Kind, d.Name,
		cmp.Or(d.Recorded, "unavailable"), cmp.Or(d.Actual, "unavailable"))
}

func (re ReindexSection) driftDetail() string {
	var names []string
	for _, d := range re.Drift {
		names = append(names, d.description())
	}
	if len(names) == 0 {
		return ""
	}
	count := "Check the collation versions."
	if re.DriftTotal > 1 {
		count = fmt.Sprintf("Check %d collation discrepancies.", re.DriftTotal)
	}
	return count + " " + named(names) + ". " + collationReview
}

const collationReview = "Verify all dependent objects before recording a new version."
