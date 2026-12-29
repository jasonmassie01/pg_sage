package upgradecheck

import (
	"fmt"
	"strconv"
)

func (d *postUpgradeDraft) addBoundaryReviews(in postUpgradeInput) {
	src, dst := majorOf(in.Change.Old), in.Change.NewMajor()
	b := in.Brief
	if in.MismatchedMajor != 0 {
		d.Operator = append(d.Operator, fmt.Sprintf(
			"The event records PostgreSQL %d. This server runs PostgreSQL %d. "+
				"Confirm the current upgrade before planning maintenance.", dst, in.MismatchedMajor))
	}
	exact := b != nil && b.Source.Major == src && b.Target.Major == dst
	changes := textBoundary(src, dst)
	currentGap := in.LiveText != nil && !in.LiveText.InventoryComplete
	if changes != "" && (!exact || !b.CollationReindex.InventoryComplete || currentGap) {
		d.Operator = append(d.Operator, fmt.Sprintf(
			"The text inventory for PostgreSQL %d to %d is incomplete. "+
				"Check search indexes, stored values and text expressions before relying "+
				"on results. %s", src, dst, changes))
	}
	if exact || (changes == "" && b != nil) {
		d.addTextReviews(b.CollationReindex, in.MismatchedMajor != 0)
	}
	if in.LiveText != nil {
		var now postUpgradeDraft
		now.addTextReviews(*in.LiveText, true)
		seen := make(map[string]bool, len(d.Operator))
		for _, work := range d.Operator {
			seen[work] = true
		}
		for _, work := range now.Operator {
			if !seen[work] {
				d.Operator = append(d.Operator, work)
				seen[work] = true
			}
		}
	}
}

// A library version can remain unchanged while the search semantics change.
// Preserve named checks in the durable manual finding even when the live
// drift query returns nothing. A dependency is never an executable command.
func (d *postUpgradeDraft) addTextReviews(re ReindexSection, stale bool) {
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
		d.Operator = append(d.Operator, "Check "+strconv.Quote(item.Name)+". "+
			textReviewAdvice(item.Kind))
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
