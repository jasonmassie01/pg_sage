package upgradecheck

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/executor"
)

// Each action cites one finding and pins one reviewed relation. Index rebuilds
// follow the entire statistics phase. Exclusions and overflow go to the operator.

// PostUpgradeCategory is the sage.findings category of the post-upgrade
// steps' findings (each executable plan step cites one).
const PostUpgradeCategory = "post_upgrade"

// StatisticsCarriedOver is why a plan to PostgreSQL 18 or later has no
// ANALYZE step.
const StatisticsCarriedOver = "statistics carried over"

const (
	// maxPostUpgradeTargets bounds a step's target queries.
	maxPostUpgradeTargets = 20
	// changeplan also bounds the display name in scope, including SQL quoting.
	maxScopeNameRunes      = 200
	analyzeDeadlineMinutes = 6 * 60
	reindexDeadlineMinutes = 24 * 60
	postUpgradeCreator     = "pg_sage post_upgrade"
	maxScopeItems          = 100
)

// LiveTable is a table of the upgraded server: its format('%I.%I') name,
// its size and whether pg_sage's role may ANALYZE it.
type LiveTable struct {
	DatabaseOID  uint32
	OID          uint32
	Node         uint32
	Unsupported  bool
	Parent       bool
	NeedsRefresh bool
	Name         string
	Bytes        int64
	CanMaintain  bool
}

// LiveIndex is an index whose collation's recorded version differs from
// the library's now, and whether pg_sage's role may rebuild it.
type LiveIndex struct {
	DatabaseOID, OID, Node  uint32
	Index, Table            string
	PlainTextKey, Collation string
	Total                   int // count before the live inventory cap
	CanMaintain             bool
}

// postUpgradeInput is what one plan is built from.
type postUpgradeInput struct {
	Database        string
	DatabaseID      *int
	Change          VersionChange
	MismatchedMajor int             // nonzero when the event cannot describe this server
	Brief           *Brief          // the stored pre-upgrade brief; nil when none
	LiveText        *ReindexSection // destination dependencies, never a source of steps
	Tables          []LiveTable
	Reindex         []LiveIndex
	Fallback        []int64 // the live top statements, when the brief names none
	// MaxTableBytes is the executor's ANALYZE size bound
	// (tuner.analyze_max_table_mb); 0 is none.
	MaxTableBytes int64
}

// postUpgradeFinding is the finding a step cites (same order as the steps).
type postUpgradeFinding struct {
	Ident, ObjectType, Title, Recommendation, SQL string
	Detail                                        map[string]any
}

// postUpgradeDraft is the plan before its findings are raised, with what
// pg_sage leaves to the operator and what it skipped, and why.
type postUpgradeDraft struct {
	Plan     changeplan.Plan
	Findings []postUpgradeFinding
	Operator []string
	Skipped  []string
}

// originRef keys a post-upgrade plan by database and new version.
func originRef(database string, newVersion int) string {
	return "post_upgrade:" + database + ":" + strconv.Itoa(newVersion)
}

func buildPostUpgrade(in postUpgradeInput) postUpgradeDraft {
	major := in.Change.NewMajor()
	d := postUpgradeDraft{Plan: changeplan.Plan{DatabaseID: in.DatabaseID,
		Origin: changeplan.OriginGenerator, OriginRef: originRef(in.Database, in.Change.New),
		Status: changeplan.StatusProposed, CreatedBy: postUpgradeCreator}}
	shares := briefShares(in.Brief)
	if major >= 18 {
		d.Skipped = append(d.Skipped, "Confirm which "+StatisticsCarriedOver+
			". PostgreSQL 18+ pg_upgrade normally transfers most planner statistics. "+
			"Check the upgrade method and --no-statistics. Run ANALYZE for missing or "+
			"extended statistics. Check extension statistics separately.")
	}
	// Reserve room after the transfer and text reminders for the first
	// table needing manual work. Keep every example in the full review.
	textDetails := d.addBoundaryReviews(in)
	if in.MismatchedMajor == 0 {
		d.addAnalyze(in, shares)
	}
	d.Operator = append(d.Operator, textDetails...)
	if in.MismatchedMajor == 0 {
		d.addReindexes(in, shares)
	}
	d.finish()
	d.Plan.Goal = upgradeGoal(major, d.Plan)
	return d
}

// The approval surface must describe only the work in this proposal.
func upgradeGoal(major int, p changeplan.Plan) string {
	tables, indexes := 0, 0
	for _, s := range p.Steps {
		switch s.ActionType {
		case "analyze_table":
			tables++
		case ReindexAction:
			indexes++
		}
	}
	prefix := fmt.Sprintf("PostgreSQL %d. ", major)
	if tables == 0 {
		if indexes == 0 {
			return prefix + "No automatic steps."
		}
		return prefix + "Rebuild " + indexCount(indexes) + "."
	}
	work := "Refresh statistics on " + plural(tables, "table")
	if indexes > 0 {
		work += ", then rebuild " + indexCount(indexes)
	}
	return prefix + work + "."
}

func indexCount(n int) string {
	if n == 1 {
		return "1 index"
	}
	return strconv.Itoa(n) + " indexes"
}

func briefShares(b *Brief) []TableShare {
	if b == nil {
		return nil
	}
	return b.QueryTime.Items
}

// analyzeOrder is the tables the role may ANALYZE, by the brief's share
// first, then by size (largest first) and name. Keep excluded names for review.
func analyzeOrder(shares []TableShare, tables []LiveTable) (ordered, denied []string) {
	rest := slices.Clone(tables)
	slices.SortFunc(rest, func(a, b LiveTable) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Name, b.Name))
	})
	allowed := map[string]bool{}
	for _, t := range rest {
		allowed[t.Name] = t.CanMaintain
		if !t.CanMaintain {
			denied = append(denied, t.Name)
		}
	}
	seen := map[string]bool{}
	for _, s := range shares {
		if allowed[s.Table] && !seen[s.Table] {
			ordered, seen[s.Table] = append(ordered, s.Table), true
		}
	}
	for _, t := range rest {
		if t.CanMaintain && !seen[t.Name] {
			ordered, seen[t.Name] = append(ordered, t.Name), true
		}
	}
	return ordered, denied
}

// targetsOf is the distinct query ids the shares of tables record, in
// share order, bounded.
func targetsOf(shares []TableShare, tables map[string]bool) []int64 {
	var out []int64
	for _, s := range shares {
		for _, id := range s.QueryIDs {
			if tables[s.Table] && len(out) < maxPostUpgradeTargets && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

func bounded(ids []int64) []int64 {
	var picked []int64
	for _, id := range ids {
		if !slices.Contains(picked, id) {
			picked = append(picked, id)
			if len(picked) == maxPostUpgradeTargets {
				break
			}
		}
	}
	return picked
}

func vacuumdbText(database, why string) string {
	return fmt.Sprintf("%s. Check permissions and timing for %q. "+
		"Consider vacuumdb --analyze-in-stages only for the reviewed tables.", why, database)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// eligibleTables keeps the same physical scope as executor.readAnalyzeTable.
// Treat a read cap or unsupported object as work left for a person.
func (d *postUpgradeDraft) eligibleTables(in postUpgradeInput) []LiveTable {
	tables := in.Tables
	if len(tables) > maxLiveTables {
		tables = tables[:maxLiveTables]
	}
	var kept []LiveTable
	var over, unsupported []string
	for _, t := range tables {
		// Keep the sentinel until after reporting the catalog limit. It
		// describes the input, including rows with transferred statistics.
		if in.Change.NewMajor() >= 18 && !t.NeedsRefresh {
			continue
		}
		switch {
		case t.Unsupported || t.OID == 0 || (t.Node == 0) != t.Parent || t.DatabaseOID == 0 || t.Bytes < 0 ||
			t.Name == "" || utf8.RuneCountInString(t.Name) > maxScopeNameRunes:
			unsupported = append(unsupported, t.Name)
		case in.MaxTableBytes > 0 && t.Bytes > in.MaxTableBytes:
			over = append(over, t.Name)
		default:
			kept = append(kept, t)
		}
	}
	if len(over) > 0 {
		d.Operator = append(d.Operator, vacuumdbText(in.Database, plural(len(over), "table")+
			" above tuner.analyze_max_table_mb"+reviewNames(over)))
	}
	if len(unsupported) > 0 {
		d.Operator = append(d.Operator, vacuumdbText(in.Database, plural(len(unsupported), "table")+
			" need review for partitions, inheritance or identity"+reviewNames(unsupported)))
	}
	return kept
}

func (d *postUpgradeDraft) addAnalyze(in postUpgradeInput, shares []TableShare) {
	tables := d.eligibleTables(in)
	ordered, denied := analyzeOrder(shares, tables)
	if len(denied) > 0 {
		d.Operator = append(d.Operator, vacuumdbText(in.Database, plural(len(denied), "table")+
			" pg_sage's role may not ANALYZE"+reviewNames(denied)))
	}
	index := make(map[string]LiveTable, len(tables))
	for _, t := range tables {
		index[t.Name] = t
	}
	var missing []string
	// Keep the workload order within each class. Parents are reviewed last.
	slices.SortStableFunc(ordered, func(a, b string) int {
		if index[a].Parent == index[b].Parent {
			return 0
		}
		if index[a].Parent {
			return 1
		}
		return -1
	})
	for _, name := range ordered {
		targets := targetsOf(shares, map[string]bool{name: true})
		if len(targets) == 0 {
			targets = bounded(in.Fallback)
		}
		if len(targets) == 0 {
			missing = append(missing, name)
			continue
		}
		d.addTable(in.Change, index[name], targets)
	}
	if len(missing) > 0 {
		d.Operator = append(d.Operator, vacuumdbText(in.Database,
			plural(len(missing), "table")+" with no target queries for verification"+reviewNames(missing)))
	}
	// Keep the catalog limit visible without displacing a named table.
	if len(in.Tables) > maxLiveTables {
		d.Operator = append(d.Operator, vacuumdbText(in.Database,
			"more than "+strconv.Itoa(maxLiveTables)+" tables. Check remaining schemas"))
	}
}

func (d *postUpgradeDraft) addTable(change VersionChange, t LiveTable, targets []int64) {
	// Only PostgreSQL's format('%I.%I') from the live catalog supplies identifiers.
	sql := "ANALYZE " + t.Name
	if t.Parent && change.NewMajor() >= 18 {
		sql = "ANALYZE ONLY " + t.Name
	}
	d.add(analyzeStep(sql, targets), postUpgradeFinding{
		Ident: fmt.Sprintf("analyze %s %d/%d/%d/%d",
			t.Name, change.New, t.DatabaseOID, t.OID, t.Node),
		ObjectType: "table", SQL: sql,
		Title: fmt.Sprintf("Refresh statistics for %s after upgrading to PostgreSQL %d",
			t.Name, change.NewMajor()),
		Recommendation: "Review this table before refreshing its planner statistics.",
		Detail: map[string]any{"analyze_dbid": t.DatabaseOID, "analyze_relid": t.OID,
			"analyze_node": t.Node, "analyze_parent": t.Parent, "change": change.EventID, "table": t.Name,
			"order": "query_time_share then size"}})
	d.pin(t.Name, t.DatabaseOID, t.OID, t.Node)
	pins := d.Plan.Scope.UpgradeTargets
	pins[len(pins)-1].Parent = t.Parent
}

// Empty modification counters after pg_upgrade make the measurement
// inconclusive. A missing execution receipt instead needs a human check.
func analyzeStep(sql string, targets []int64) changeplan.Step {
	return changeplan.Step{Kind: changeplan.KindAction, ActionType: "analyze_table",
		ProposedSQL: sql, TargetQueryIDs: targets, Metric: changeplan.MetricTimePerCall,
		ExpectedDirection: changeplan.DirectionDown, ExpectedSource: changeplan.SourceNone,
		DeadlineMinutes: analyzeDeadlineMinutes, OnRegressed: changeplan.ActionHaltAsk,
		OnInconclusive: changeplan.ActionKeep, OnUnverifiable: changeplan.ActionHaltAsk}
}

func (d *postUpgradeDraft) pin(name string, db, oid, node uint32) {
	scope := &d.Plan.Scope
	scope.Objects = append(scope.Objects, name)
	scope.UpgradeTargets = append(scope.UpgradeTargets, executor.UpgradeTarget{
		Database: db, Relation: oid, Node: node})
}

func (d *postUpgradeDraft) add(s changeplan.Step, f postUpgradeFinding) {
	s.Ordinal = len(d.Plan.Steps) + 1
	d.Plan.Steps = append(d.Plan.Steps, s)
	d.Findings = append(d.Findings, f)
}

// Statistics steps form a chain in workload order. Each independent
// rebuild requires the last kept statistics step and all its predecessors.
func (d *postUpgradeDraft) finish() {
	ids := map[int64]bool{}
	last := 0
	for _, s := range d.Plan.Steps {
		if last != 0 {
			d.Plan.Edges = append(d.Plan.Edges, changeplan.Edge{From: last, To: s.Ordinal})
		}
		if s.ActionType == "analyze_table" {
			last = s.Ordinal
		}
		for _, id := range s.TargetQueryIDs {
			if !ids[id] && len(d.Plan.Scope.QueryIDs) < maxScopeItems {
				ids[id] = true
				d.Plan.Scope.QueryIDs = append(d.Plan.Scope.QueryIDs, id)
			}
		}
	}

}

// addReindexes adds a reindex step for each brief-listed index whose
// collation version still differs, in brief order, within the step bound.
func (d *postUpgradeDraft) addReindexes(in postUpgradeInput, shares []TableShare) {
	var re ReindexSection
	if in.Brief != nil {
		re = in.Brief.CollationReindex
	}
	budget := changeplan.MaxSteps
	if n := d.Plan.RefreshCount(); n >= changeplan.MaxSteps {
		budget += n - 1
	}
	live := map[string]LiveIndex{}
	for _, ix := range in.Reindex {
		live[ix.Index] = ix
	}
	for _, item := range re.Items {
		ix, ok := live[item.Index]
		delete(live, item.Index)
		if !ok || re.manualIndex(item) {
			continue
		}
		sql := "REINDEX INDEX CONCURRENTLY " + ix.Index
		switch {
		case !ix.matches(item):
			d.Operator = append(d.Operator, "Check "+strconv.Quote(item.Index)+
				". Its current definition could not be verified. "+verifyIndexResults)
		case utf8.RuneCountInString(ix.Index) > maxScopeNameRunes:
			d.Operator = append(d.Operator, sql+": past the plan's object name bound")
		case !ix.CanMaintain:
			d.Operator = append(d.Operator, sql+": pg_sage's role does not own "+ix.Table+
				"; run it as its owner")
		case len(d.Plan.Steps) >= budget:
			d.Operator = append(d.Operator, "Check "+strconv.Quote(ix.Index)+
				" separately. It exceeds the "+strconv.Itoa(changeplan.MaxSteps)+
				"-step limit. "+verifyIndexResults)
		default:
			d.addReindex(in, ix, sql, reindexTargets(shares, ix, in.Fallback))
		}
	}
	d.addLiveReviews(in.Reindex, live)
}

// Even legacy advice needs a proven ordinary key on the same table. Compare
// every available source field before pinning the live physical identity.
func (ix LiveIndex) matches(item ReindexStep) bool {
	return ix.DatabaseOID != 0 && ix.OID != 0 && ix.Node != 0 && ix.Table == item.Table &&
		ix.PlainTextKey != "" && (item.PlainTextKey == "" || ix.PlainTextKey == item.PlainTextKey) &&
		(len(item.Collations) == 0 || len(item.Collations) == 1 &&
			item.Collations[0] != "" && ix.Collation == item.Collations[0])
}

// reindexTargets are the statements on the index's table, else the
// live top statements. Never borrow the other tables' pre-upgrade workload.
func reindexTargets(shares []TableShare, ix LiveIndex,
	fallback []int64) []int64 {
	if t := targetsOf(shares, map[string]bool{ix.Table: true}); len(t) > 0 {
		return t
	}
	return bounded(fallback)
}

func (d *postUpgradeDraft) addReindex(in postUpgradeInput, ix LiveIndex, sql string,
	targets []int64) {
	if len(targets) == 0 {
		d.Operator = append(d.Operator, sql+": there are no target queries to verify "+
			"it by; run it in a quiet hour")
		return
	}
	// The rollback rebuilds the index again: a reindex changes no content,
	// so undoing it is one more valid build (the engine reads it back).
	d.add(changeplan.Step{Kind: changeplan.KindAction, ActionType: ReindexAction,
		ProposedSQL: sql, RollbackSQL: sql, TargetQueryIDs: targets,
		Metric: changeplan.MetricTimePerCall, ExpectedDirection: changeplan.DirectionNone,
		ExpectedSource: changeplan.SourceNone, DeadlineMinutes: reindexDeadlineMinutes,
		OnRegressed: changeplan.ActionHaltAsk, OnUnverifiable: changeplan.ActionKeep},
		postUpgradeFinding{Ident: fmt.Sprintf("reindex %s %d/%d/%d/%d",
			ix.Index, in.Change.New, ix.DatabaseOID, ix.OID, ix.Node),
			ObjectType: "index", SQL: sql,
			Title: "Rebuild " + ix.Index + ": its collation version changed with the upgrade",
			Recommendation: "keys may sort differently under the new collation library; " +
				"rebuild the index, then ALTER COLLATION ... REFRESH VERSION",
			Detail: map[string]any{"table": ix.Table, "change": in.Change.EventID,
				"upgrade_index": executor.UpgradeTarget{
					Database: ix.DatabaseOID, Relation: ix.OID, Node: ix.Node}}})
	d.pin(ix.Index, ix.DatabaseOID, ix.OID, ix.Node)
}
