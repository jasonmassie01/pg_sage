package upgradecheck

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/pgversion"
)

// hoursPerMonth is the billing month of AWS and Azure (730 h).
const hoursPerMonth = 730.0

// maxNamed bounds the objects a checklist step names.
const maxNamed = 10

// extendedSupportProviders bill extended support once a major leaves
// standard support (R4 §2.1).
var extendedSupportProviders = map[string]bool{pgversion.RDS: true,
	pgversion.Aurora: true, providerAzure: true}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// costOfWaiting prices the wait at the operator's rate only; the DBA
// hours are always stated, as an estimate with their formula.
func costOfWaiting(b Brief, rate *ExtendedSupportRate) CostOfWaiting {
	out := CostOfWaiting{DBAHours: dbaHours(b)}
	if !extendedSupportProviders[b.Provider] {
		out.Status = CostNotApplicable
		out.Reason = fmt.Sprintf("provider %q bills no extended support; past its end of "+
			"support a major gets no fixes", b.Provider)
		return out
	}
	switch {
	case rate == nil:
		out.Status, out.Reason = CostUnpriced, "set cost.rates[].extended_support_per_"+
			"vcpu_hour and vcpus for this database to price the wait"
		return out
	case rate.VCPUs <= 0:
		out.Status, out.Reason = CostUnpriced, "the rate has no vcpus: set "+
			"cost.rates[].vcpus to price the wait"
		return out
	}
	out.Status, out.Currency, out.RateAsOf = CostPriced, rate.Currency, rate.AsOf
	out.PerMonth = round2(rate.PerVCPUHour * float64(rate.VCPUs) * hoursPerMonth)
	out.Formula = fmt.Sprintf("%g per vCPU-hour x %d vCPUs x %g h/month = %.2f %s per "+
		"month; accrued = months in extended support x per month", rate.PerVCPUHour,
		rate.VCPUs, hoursPerMonth, out.PerMonth, rate.Currency)
	w, ok := pgversion.Support(b.Provider, b.Source.Major)
	end := w.EndTime()
	if !ok || end.IsZero() {
		out.Reason = fmt.Sprintf("%s's standard-support end for PostgreSQL %d is not in "+
			"pg_sage's dated table: months unknown", b.Provider, b.Source.Major)
		return out
	}
	from := end.AddDate(0, 0, 1)
	out.ExtendedSupportFrom = from.Format(time.DateOnly)
	out.Months = wholeMonths(from, b.BuiltAt)
	out.Accrued = round2(float64(out.Months) * out.PerMonth)
	out.Reason = fmt.Sprintf("PostgreSQL %d is billed extended support on %s from %s",
		b.Source.Major, b.Provider, out.ExtendedSupportFrom)
	return out
}

// wholeMonths is the whole months from from to now, 0 before from.
func wholeMonths(from, now time.Time) int {
	m := (now.Year()-from.Year())*12 + int(now.Month()-from.Month())
	if now.Day() < from.Day() {
		m--
	}
	return max(m, 0)
}

func dbaHours(b Brief) HoursEstimate {
	ext := 0
	for _, e := range b.ExtensionPath.Items {
		if e.Blocker || !slices.Contains(e.TargetVersions, e.InstalledVersion) {
			ext++
		}
	}
	low := 4 + 2*float64(len(b.Blockers.Items)) + float64(b.SlotPlan.Total) +
		0.5*float64(ext) + 0.1*float64(b.CollationReindex.Total)
	low = math.Round(low*10) / 10
	return HoursEstimate{Low: low, High: 2 * low, Formula: "estimate: low = 4 h + 2 h per " +
		"blocker + 1 h per slot or subscription + 0.5 h per extension to act on + " +
		"0.1 h per index to reindex; high = 2 x low (rehearsal reruns)"}
}

// named joins up to maxNamed names, then counts the rest.
func named(names []string) string {
	if len(names) > maxNamed {
		return strings.Join(names[:maxNamed], "; ") + "; and " +
			strconv.Itoa(len(names)-maxNamed) + " more"
	}
	return strings.Join(names, "; ")
}

// sectionDetail is a step's detail: unknown with its reason, none, or the
// names.
func sectionDetail(s Section, names []string, none string) string {
	switch {
	case s.State == SectionUnknown && len(names) > 0:
		return "unknown: " + s.Reason + " (" + named(names) + ")"
	case s.State == SectionUnknown:
		return "unknown: " + s.Reason
	case len(names) == 0:
		return none
	}
	return named(names)
}

// Measure the stored column. Computing the same bytes again can lose compression.
const compressionCheck19 = "Compare pg_column_compression on stored, non-NULL column values. " +
	"Check old values, INSERT ... SELECT copies and regenerated values. " +
	"Copied values can retain their compression. A NULL result means uncompressed. " +
	"Small values and EXTERNAL storage can explain it. For new input, check column overrides " +
	"and run SHOW default_toast_compression in the writing session. " +
	"PostgreSQL 19 defaults to lz4 when available, otherwise pglz."

func rehearsalChecks19() []string {
	return []string{
		"Time large queries on the copy and compare plans. " +
			"Check whether JIT is available. PostgreSQL 19 defaults it to off.",
		compressionCheck19,
		"If you use cost delay, time parallel VACUUM on the copy. " +
			"Workers now share the cost limit with the leader.",
	}
}

func rehearsalDetail(b Brief) string {
	const first = "Upgrade the copy, refresh its statistics, and compare your ten most used queries."
	if b.Method == PGUpgrade && b.Source.Major >= 14 && b.Source.Major <= 18 &&
		b.Target.Major == 19 {
		return first + " " + strings.Join(rehearsalChecks19(), " ")
	}
	return first
}

// checklist is the ordered plan: blockers, extensions, reindex, slots,
// rehearsal, the operator's cutover, then the post-upgrade steps.
func checklist(b Brief, inspectedText bool) []ChecklistStep {
	steps := []ChecklistStep{
		{Step: "resolve_blockers", Title: "Resolve the blockers", Owner: "operator",
			Detail: blockerDetail(b.Blockers)},
		{Step: "extension_path", Title: "Prepare each extension's path", Owner: "operator",
			Detail: extensionDetail(b)},
		{Step: "reindex_plan", Title: "Check stored search data and plan index rebuilds",
			Owner: "pg_sage", Detail: reindexDetail(b.CollationReindex, emptyIndexDetail(b))},
		{Step: "slot_plan", Title: "Plan each logical slot and subscription",
			Owner: "operator", Detail: sectionDetail(b.SlotPlan.Section, slotNames(b),
				"no logical slots or subscriptions")},
		{Step: "rehearsal", Title: "Try the upgrade on a copy first", Owner: "operator",
			Detail: rehearsalDetail(b)},
		{Step: "cutover", Title: "Cut over", Owner: "operator",
			Detail: fmt.Sprintf("the upgrade itself stays with the operator: run %s to "+
				"PostgreSQL %d in a window; pg_sage does not run it", b.Method,
				b.Target.Major)},
		{Step: "post_upgrade", Title: "After the upgrade", Owner: "operator",
			Detail: postUpgradeDetail(b)},
	}
	re := b.CollationReindex
	if re.State == SectionKnown && inspectedText {
		steps[2].Detail = strings.TrimSuffix(steps[2].Detail, ".") + ". " + textScope
	}
	if re.needsOperator() || inspectedText {
		steps[2].Owner = "operator"
		steps[6].Detail += " Repeat the text and index checks from step 3 after cutover."
	}
	if c := b.PG19Objects; c != nil {
		// Partial reads carry both the specific gaps and any confirmed actions.
		if slices.Contains(b.Blockers.Unknown, objects19Key) || c.Totals[databaseOIDKind] > 0 {
			steps[0].Detail = c.Reason + " " + steps[0].Detail
		} else if c.Status == Block && c.Totals["btree_gist"] > 0 {
			steps[0].Detail = network19Action + " " + steps[0].Detail
		}
	}
	if b.Settings != nil && b.Settings.Status != Pass {
		steps[0].Detail += ". " + b.Settings.Reason
	}
	if b.ClusterSettings != nil {
		steps[0].Detail = strings.TrimSuffix(steps[0].Detail, ".") + ". " + b.ClusterSettings.Reason
	}
	if b.TargetAvailability != "" {
		steps[0].Detail += " " + b.TargetAvailability
	}
	for i := range steps {
		steps[i].Order = i + 1
	}
	return steps
}

func blockerDetail(s BlockerSection) string {
	parts := make([]string, 0, len(s.Items))
	for _, bl := range s.Items {
		if bl.Check == objects19Key {
			parts = append(parts, fmt.Sprintf("%s: %d (%s)", bl.Title, bl.Total, bl.Check))
			continue
		}
		title := bl.Title
		if bl.Check != clusterSettingsKey {
			title = bl.Check + ": " + title
		}
		count := strconv.Itoa(bl.Total)
		if bl.Check == "U6" && bl.Total > 1 {
			// U6 can include advisory rows alongside a restore blocker.
			count += " settings reviewed"
		}
		parts = append(parts, title+" ("+count+")")
	}
	if len(s.Unknown) > 0 {
		out := "Checks incomplete. Verify " + unknownCheckNames(s.Unknown)
		if len(parts) > 0 {
			out += ". Resolve " + named(parts)
		}
		return out
	}
	if len(parts) > 0 {
		return named(parts)
	}
	return NoBlockersFound
}

func extensionDetail(b Brief) string {
	section := b.ExtensionPath
	detail := sectionDetail(section.Section, extensionNames(b), "no extensions beyond plpgsql")
	if section.State == SectionKnown && len(section.Items) > 0 && section.Reason != "" {
		detail += ". " + section.Reason
	}
	return detail
}

func extensionNames(b Brief) []string {
	var out []string
	for _, e := range b.ExtensionPath.Items {
		out = append(out, e.Extension+" "+e.InstalledVersion+": "+e.Path)
	}
	return out
}

func emptyIndexDetail(b Brief) string {
	// Keep existing brief hashes outside the physical PostgreSQL 19 object check.
	if b.PG19Objects == nil {
		return "No index rebuilds identified"
	}
	for _, skip := range b.CollationReindex.Skipped {
		if skip == stableTextProvider || strings.HasPrefix(skip, "index: ") {
			return "The collation check found no indexes to rebuild"
		}
	}
	return "The collation and text checks found no indexes to rebuild"
}

func reindexDetail(re ReindexSection, none string) string {
	var indexes, columns, review []string
	manual := false
	for _, r := range re.Items {
		if re.manualIndex(r) {
			indexes = append(indexes, "verify "+r.Index)
			manual = true
		} else {
			indexes = append(indexes, r.Action+" "+r.Index)
		}
	}
	for _, item := range re.Review {
		review = append(review, item.Kind+" "+item.Name)
	}
	for _, v := range re.Stored {
		columns = append(columns, v.Column)
	}
	detail := strings.TrimSuffix(sectionDetail(re.Section, indexes, none), ".")
	if drift := re.driftDetail(); drift != "" {
		detail += ". " + drift
	}
	if manual {
		detail += ". " + verifyIndexResults
	}
	if re.Total > len(indexes) || re.AtLeast {
		count := strconv.Itoa(re.Total)
		if re.AtLeast {
			count = "at least " + count
		}
		detail += ". Inventory the full set of " + count + " indexes before proceeding"
	}
	if re.StoredTotal > 0 {
		detail += ". Stored search columns (" + strconv.Itoa(re.StoredTotal) + "): " +
			named(columns) + ". " + storedGuidance
	}
	if re.ReviewTotal > 0 {
		detail += ". Verify " + strconv.Itoa(re.ReviewTotal) + " text dependencies on a copy. " +
			named(review)
		if re.ReviewTotal > len(review) {
			detail += ". Inventory the remaining expressions before proceeding."
		}
	}
	return detail
}

func slotNames(b Brief) []string {
	var out []string
	for _, s := range b.SlotPlan.Items {
		out = append(out, s.Kind+" "+s.Name+" ("+s.Consumer+"): "+s.Step)
	}
	return out
}

func postUpgradeDetail(b Brief) string {
	stats := "Run ANALYZE in every upgraded database"
	if b.Method == PGUpgrade && b.Target.Major >= 19 {
		stats = "Follow the analysis commands printed by pg_upgrade. First run " +
			"vacuumdb --all --analyze-in-stages --missing-stats-only, then " +
			"vacuumdb --all --analyze-only"
	} else if b.Method == PGUpgrade && b.Target.Major == 18 {
		stats = "Run ANALYZE in each database for missing and extended statistics. " +
			"Check whether pg_upgrade transferred the other statistics"
	}
	return stats + ". pg_sage can propose maintenance for individual objects. " +
		"You own the cluster-wide work. Apply only extension changes rehearsed on " +
		"a copy. Refresh collation versions after validating the affected indexes."
}

// briefHash is the sha256 of the brief's content without its build time,
// its rehearsal and its query-time share: the share moves with every
// statement run, so it would store a row per build of a delta-only
// history; StoreBrief refreshes it on the latest row instead.
func briefHash(b Brief) string {
	b.BuiltAt, b.Hash, b.Rehearsal = time.Time{}, "", nil
	b.QueryTime = QueryTimeSection{}
	doc, err := json.Marshal(b)
	if err != nil { // a Brief is plain data; Marshal cannot fail on it
		return ""
	}
	sum := sha256.Sum256(doc)
	return hex.EncodeToString(sum[:])
}
