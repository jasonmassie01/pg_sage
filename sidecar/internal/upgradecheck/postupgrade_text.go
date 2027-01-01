package upgradecheck

import (
	"fmt"
	"strconv"
	"strings"
)

const currentRouting = "Verify row routing and compare results with partition pruning on and off."

func textInventoryWarning(src, dst int) string {
	return fmt.Sprintf("The text inventory for PostgreSQL %d to %d is incomplete. "+
		"Check search indexes, stored values and text expressions before relying "+
		"on results. %s", src, dst, textBoundary(src, dst))
}

func (d *postUpgradeDraft) addBoundaryReviews(in postUpgradeInput) []string {
	src, dst := majorOf(in.Change.Old), in.Change.NewMajor()
	b := in.Brief
	if in.MismatchedMajor != 0 {
		d.Operator = append(d.Operator, fmt.Sprintf(
			"The event records PostgreSQL %d. This server runs PostgreSQL %d. "+
				"Confirm the current upgrade before planning maintenance.", dst, in.MismatchedMajor))
	}
	exact := b != nil && b.Source.Major == src && b.Target.Major == dst
	changes := textBoundary(src, dst)
	var lead []string
	var examples map[string]string
	if src >= 14 && src < 19 && dst == 19 {
		lead = append(lead, textScope)
		examples = make(map[string]string)
	}
	currentGap := in.LiveText != nil && !in.LiveText.InventoryComplete
	if changes != "" && (!exact || !b.CollationReindex.InventoryComplete || currentGap) {
		lead = append(lead, textInventoryWarning(src, dst))
	}
	var remaining postUpgradeDraft
	// Show a current example first. Keep distinct earlier work in the details.
	if in.LiveText != nil {
		remaining.addTextReviews(*in.LiveText, true, examples)
	}
	if exact || (changes == "" && b != nil) {
		remaining.addTextReviews(b.CollationReindex, in.MismatchedMajor != 0, examples)
	}
	// Statistics and a possible version mismatch occupy two of the three
	// visible items. Keep the inventory warning and both examples together.
	if len(lead) > 0 {
		d.Operator = append(d.Operator, textSummary(lead, examples))
	}
	seen := make(map[string]bool)
	details := remaining.Operator[:0]
	for _, work := range remaining.Operator {
		if !seen[work] {
			details = append(details, work)
			seen[work] = true
		}
	}
	return details
}

func textSummary(lead []string, examples map[string]string) string {
	for _, kind := range []string{"partition key", "materialized view"} {
		if example := examples[kind]; example != "" {
			lead = append(lead, example)
		}
	}
	return strings.Join(lead, " ")
}

// A library version can remain unchanged while the search semantics change.
// Preserve named checks in the durable manual finding even when the live
// drift query returns nothing. A dependency is never an executable command.
func (d *postUpgradeDraft) addTextReviews(re ReindexSection, stale bool,
	examples map[string]string) {
	if re.State == SectionUnknown && !re.InventoryComplete {
		d.Operator = append(d.Operator, "The text and collation checks were incomplete. "+
			"Review the current definitions and validate the affected results.")
	}
	for _, drift := range re.Drift {
		d.Operator = append(d.Operator, "Check "+strconv.Quote(drift.description())+
			". "+collationReview)
	}
	for _, value := range re.Stored {
		d.Operator = append(d.Operator, "Check "+strconv.Quote(value.Column)+". "+storedGuidance)
	}
	for _, item := range re.Review {
		advice := textReviewAdvice(item.Kind)
		if item.Kind == "partition key" {
			advice = currentRouting
		}
		work := "Check " + strconv.Quote(item.Name) + ". " + advice
		if examples != nil && (item.Kind == "partition key" || item.Kind == "materialized view") {
			if first := examples[item.Kind]; first == "" || first == work {
				examples[item.Kind] = work
				continue
			}
		}
		d.Operator = append(d.Operator, work)
	}
	for _, item := range re.Items {
		if stale || re.manualIndex(item) {
			d.Operator = append(d.Operator, "Check "+strconv.Quote(item.Index)+". "+
				verifyIndexResults)
		}
	}
	d.reviewTail("collation discrepancies", len(re.Drift), re.DriftTotal, false)
	d.reviewTail("stored values", len(re.Stored), re.StoredTotal, false)
	d.reviewTail("text dependencies", len(re.Review), re.ReviewTotal, false)
	d.reviewTail("indexes", len(re.Items), re.Total, re.AtLeast)
}

// The destination library can differ even when the source found no drift.
// Name newly affected indexes in catalog order, separately from the saved cap.
func (d *postUpgradeDraft) addLiveReviews(keys []LiveIndex, unseen map[string]LiveIndex) {
	if len(keys) == 0 {
		return
	}
	shown := 0
	for _, key := range keys {
		if _, ok := unseen[key.Index]; ok && shown < MaxRows {
			d.Operator = append(d.Operator, "Check "+strconv.Quote(key.Index)+
				". The brief did not list this affected index. "+verifyIndexResults)
			shown++
		}
	}
	if shown < len(unseen) {
		d.Operator = append(d.Operator, fmt.Sprintf(
			"Listed %d of %d additional indexes. Review the remaining definitions.",
			shown, len(unseen)))
	}
	if keys[0].Total > len(keys) {
		d.Operator = append(d.Operator, fmt.Sprintf(
			"The live check read %d of %d affected indexes. Verify the remaining indexes.",
			len(keys), keys[0].Total))
	}
}

func (d *postUpgradeDraft) reviewTail(kind string, shown, total int, atLeast bool) {
	if shown >= total && !atLeast {
		return
	}
	qualifier := ""
	if atLeast {
		qualifier = "at least "
	}
	d.Operator = append(d.Operator, fmt.Sprintf("The check named %d of %s%d %s. "+
		"Inventory and verify the remaining objects.", shown, qualifier, total, kind))
}
