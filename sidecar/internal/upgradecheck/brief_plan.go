package upgradecheck

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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
		if !strings.HasPrefix(e.Path, "carried") {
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

func rehearsalDetail(b Brief) string {
	const base = "Upgrade a copy. Rehearse each planned extension change, " +
		"refresh statistics and compare your ten most used queries before proceeding."
	if b.Method != PGUpgrade || b.Target.Major != 19 ||
		b.Source.Major < 14 || b.Source.Major > 18 {
		return base
	}
	detail := base + " " + compressionCheck19
	if b.Settings == nil {
		return detail
	}
	var lock, cluster bool
	for _, row := range b.Settings.Rows {
		lock = lock || row["name"] == lockCapacity
		cluster = cluster || (row["source"] == "global" && row["object"] == clusterSubject)
	}
	if lock {
		detail += " " + lockAdvice19
	}
	if cluster {
		detail += " " + clusterAdvice19
	}
	return detail
}

const sourceReset = "Reset the escape_string_warning default on the source database, " +
	"even if it is on."

var simpleDatabase = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// A saved revision exposes its seven steps without the supporting rows.
// Preserve the reason and every count. Name the reset only for a stored
// database default confirmed on this source, including an explicit "on".
func resolutionDetail(b Brief, choices []extensionChoice) string {
	detail := blockerDetail(b.Blockers, choices)
	c := b.Settings
	if b.Method != PGUpgrade || b.Target.Major != 19 || b.Source.Major < 14 ||
		b.Source.Major > 18 || c == nil || c.ID != "U6" || c.Status != Block ||
		c.Total < 1 || !hasDatabaseWarning(c.Rows, b.Database) {
		return detail
	}
	for _, item := range b.Blockers.Items {
		if item.Check == c.ID && item.Total > 0 && item.Title == c.Title &&
			item.Reason == c.Reason {
			return strings.TrimSuffix(detail, ".") + ". " + sourceReset
		}
	}
	return detail
}

// The catalog displays quote_ident(datname). An unquoted session label
// or a name equal only after removing quotes cannot identify the database.
func hasDatabaseWarning(rows []Row, database string) bool {
	if strings.TrimSpace(database) == "" || strings.ContainsRune(database, 0) {
		return false
	}
	quoted := pgx.Identifier{database}.Sanitize()
	found := false
	for _, row := range rows {
		if row["source"] != "database" || row["name"] != "escape_string_warning" {
			continue
		}
		name := row["object"]
		if found || row["change"] != escapeWarningNote ||
			name != quoted && (name != database || !simpleDatabase.MatchString(name)) {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(row["setting"])) {
		case "0", "1", "on", "of", "off", "y", "ye", "yes", "n", "no",
			"t", "tr", "tru", "true", "f", "fa", "fal", "fals", "false":
			found = true
		default:
			return false
		}
	}
	return found
}

// checklist is the ordered plan: blockers, extensions, reindex, slots,
// rehearsal, the operator's cutover, then the post-upgrade steps.
func checklist(b Brief, choices []extensionChoice) []ChecklistStep {
	steps := []ChecklistStep{
		{Step: "resolve_blockers", Title: "Resolve the blockers", Owner: "operator",
			Detail: resolutionDetail(b, choices)},
		{Step: "extension_path", Title: "Prepare each extension's path", Owner: "operator",
			Detail: sectionDetail(b.ExtensionPath.Section, extensionNames(choices),
				"no extensions beyond plpgsql")},
		{Step: "reindex_plan", Title: "Plan the collation reindex", Owner: "pg_sage",
			Detail: sectionDetail(b.CollationReindex.Section, reindexNames(b),
				"no indexes to reindex")},
		{Step: "slot_plan", Title: "Plan each logical slot and subscription",
			Owner: "operator", Detail: sectionDetail(b.SlotPlan.Section, slotNames(b),
				"no logical slots or subscriptions")},
		{Step: "rehearsal", Title: "Try the upgrade on a copy first", Owner: "operator",
			Detail: rehearsalDetail(b)},
		{Step: "cutover", Title: "Cut over", Owner: "operator",
			Detail: fmt.Sprintf("the upgrade itself stays with the operator: run %s to "+
				"PostgreSQL %d in a window; pg_sage does not run it", b.Method,
				b.Target.Major)},
		{Step: "post_upgrade", Title: "After the upgrade", Owner: "pg_sage",
			Detail: postUpgradeDetail(b)},
	}
	for i := range steps {
		steps[i].Order = i + 1
	}
	return steps
}

// U2 groups by the most serious finding. Count names in the full inventory,
// since the limited examples can omit blockers or show one issue per name.
func blockerCount(bl Blocker, choices []extensionChoice) string {
	if bl.Check != "U2" {
		return strconv.Itoa(bl.Total)
	}
	blocked := 0
	for _, item := range choices {
		if item.Blocker {
			blocked++
		}
	}
	if blocked == 0 || blocked >= bl.Total {
		return strconv.Itoa(bl.Total)
	}
	return fmt.Sprintf("%d blocked, %d more to review", blocked, bl.Total-blocked)
}

func blockerDetail(s BlockerSection, choices []extensionChoice) string {
	parts := make([]string, 0, len(s.Items))
	for _, bl := range s.Items {
		count := blockerCount(bl, choices)
		parts = append(parts, bl.Check+" "+bl.Title+" ("+count+")")
	}
	if len(s.Unknown) > 0 {
		if len(parts) == 0 {
			return s.Reason
		}
		return s.Reason + " Resolve " + strings.Join(parts, ", ") + "."
	}
	if len(parts) > 0 {
		return named(parts)
	}
	return NoBlockersFound
}

// On a short checklist, show one example of each problem before filling
// the list with routine entries. Keep the saved inventory in catalog order.
func extensionNames(items []extensionChoice) []string {
	out := make([]string, len(items))
	for i, e := range examples(items, maxNamed) {
		out[i] = e.Extension + " " + e.InstalledVersion + ": " + e.Path
	}
	return out
}

func reindexNames(b Brief) []string {
	var out []string
	for _, r := range b.CollationReindex.Items {
		out = append(out, r.Action+" "+r.Index)
	}
	return out
}

func slotNames(b Brief) []string {
	var out []string
	for _, s := range b.SlotPlan.Items {
		out = append(out, s.Kind+" "+s.Name+" ("+s.Consumer+"): "+s.Step)
	}
	return out
}

func postUpgradeDetail(b Brief) string {
	stats := "ANALYZE every database."
	if b.Target.Major >= 18 && b.Method == PGUpgrade {
		stats = "pg_upgrade normally carries most optimizer statistics to PostgreSQL " +
			strconv.Itoa(b.Target.Major) + ". Check for gaps and ANALYZE every database."
	}
	return stats + " Check extension versions against the rehearsal. " +
		"Run the reindex steps before REFRESH COLLATION VERSION."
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
