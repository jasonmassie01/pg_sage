package upgradecheck

import (
	"fmt"
	"strconv"
)

func (d *postUpgradeDraft) addBoundaryReviews(in postUpgradeInput) {
	src, dst := majorOf(in.Change.Old), in.Change.NewMajor()
	b := in.Brief
	exact := b != nil && b.Source.Major == src && b.Target.Major == dst
	changes := textBoundary(src, dst)
	if changes != "" && (!exact || !b.CollationReindex.InventoryComplete) {
		d.Operator = append(d.Operator, fmt.Sprintf(
			"The text inventory for PostgreSQL %d to %d is incomplete. "+
				"Check search indexes, stored values and text expressions before relying "+
				"on results. %s", src, dst, changes))
	}
	if exact || (changes == "" && b != nil) {
		d.addTextReviews(b.CollationReindex)
	}
}

// A library version can remain unchanged while the search semantics change.
// Preserve named checks in the durable manual finding even when the live
// drift query returns nothing. A dependency is never an executable command.
func (d *postUpgradeDraft) addTextReviews(re ReindexSection) {
	if re.State == SectionUnknown && !re.InventoryComplete {
		d.Operator = append(d.Operator, "The saved text and collation checks were incomplete. "+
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
		if re.manualIndex(item) {
			d.Operator = append(d.Operator, "Check "+strconv.Quote(item.Index)+". "+
				verifyIndexResults)
		}
	}
	d.reviewTail("collation discrepancies", len(re.Drift), re.DriftTotal, false)
	d.reviewTail("stored values", len(re.Stored), re.StoredTotal, false)
	d.reviewTail("text dependencies", len(re.Review), re.ReviewTotal, false)
	d.reviewTail("indexes", len(re.Items), re.Total, re.AtLeast)
}

func (d *postUpgradeDraft) reviewTail(kind string, shown, total int, atLeast bool) {
	if shown >= total && !atLeast {
		return
	}
	qualifier := ""
	if atLeast {
		qualifier = "at least "
	}
	d.Operator = append(d.Operator, fmt.Sprintf("The saved brief named %d of %s%d %s. "+
		"Inventory and verify the remaining objects.", shown, qualifier, total, kind))
}
