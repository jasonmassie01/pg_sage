package firstlook

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/catalogfacts"
	"github.com/pg-sage/sidecar/internal/sqlident"
	"github.com/pg-sage/sidecar/internal/words"
)

// Index is one user index as the catalog describes it (pg_index, pg_class,
// pg_am, pg_stat_user_indexes).
type Index struct {
	Options                    []int16
	RelOptions                 []string
	ReplicaIdentity, Clustered bool
	OID, TableOID              uint32
	Schema, Table, Name        string
	// Columns is pg_index.indkey: table column numbers, 0 for an expression.
	// The first KeyColumns are key columns, the rest INCLUDE columns.
	Columns      []int16
	KeyColumns   int
	OpClasses    []uint32
	Collations   []uint32
	AccessMethod string
	Unique       bool
	Primary      bool
	// ConstraintBacked: the index enforces a primary key, unique or
	// exclusion constraint and cannot be dropped on its own.
	ConstraintBacked bool
	Valid, Ready     bool
	Predicate        string // pg_get_expr(indpred), "" when none
	Expressions      string // pg_get_expr(indexprs), "" when none
	SizeBytes        int64
	Scans            int64
	// KeyNames are the key columns' names, "" for an expression; read only
	// for invalid unique indexes (readUniqueKeys), nil when not read.
	KeyNames []string
	// NullsNotDistinct: a unique index whose NULL keys count as equal
	// (PostgreSQL 15+); read with KeyNames.
	NullsNotDistinct, Deferred bool
	// Partitioned: an index on a partitioned table (relkind 'I'); it has
	// no storage and no statistics of its own.
	Partitioned bool
	// IsPartition: attached to the partitioned index ParentOID, so it cannot
	// be dropped on its own. A detached partition's index has neither.
	IsPartition bool
	ParentOID   uint32
	// Unattached are the partitions of an invalid partitioned index's table
	// with no index attached to it, at most maxAttachListed, and
	// UnattachedTotal is how many there are; IndexDef is its
	// pg_get_indexdef. Read only for those indexes (readUnattached), which
	// sets UnattachedRead.
	Unattached      []Partition
	UnattachedTotal int
	UnattachedRead  bool
	IndexDef        string
}

// Partition is one partition of a partitioned table; Partitioned when it
// is partitioned itself.
type Partition struct {
	Schema, Name string
	Partitioned  bool
}

// ForeignKey is one foreign key constraint (pg_constraint contype 'f').
type ForeignKey struct {
	Name, Schema, Table string
	TableOID            uint32
	Columns             []int16
	ColumnNames         []string
	RefTable            string
	// TableRows is pg_class.reltuples of the referencing table; negative
	// when the table was never analyzed.
	TableRows float64
	// Partitioned: the referencing table is partitioned.
	Partitioned bool
}

const neverScannedWarnAge = 7 * 24 * time.Hour

func qualified(schema, name string) string { return schema + "." + name }

func (x Index) object() string { return qualified(x.Schema, x.Name) }

func (x Index) usable() bool { return x.Valid && x.Ready }

// keys are the key columns (indnkeyatts); a zero KeyColumns means all.
func (x Index) keys() []int16 {
	if x.KeyColumns <= 0 || x.KeyColumns > len(x.Columns) {
		return x.Columns
	}
	return x.Columns[:x.KeyColumns]
}

func (x Index) hasInclude() bool { return len(x.keys()) < len(x.Columns) }

// shapeKey identifies what an index stores and in which order.
func shapeKey(x Index) string {
	option := slices.Clone(x.Options)
	if x.AccessMethod == "btree" && len(option) > 0 && option[0]&1 != 0 {
		for i := range option {
			option[i] ^= 3
		}
	}
	return fmt.Sprintf("%d|%s|%v|%d|%v|%v|%q|%q|%v|%q", x.TableOID, x.AccessMethod,
		x.Columns, len(x.keys()), x.OpClasses, x.Collations, x.Expressions, x.Predicate,
		option, x.RelOptions)
}

func keepRank(a, b Index) int {
	rank := func(x Index) catalogfacts.Rank {
		return catalogfacts.Rank{OID: x.OID, Primary: x.Primary, Protected: x.ConstraintBacked,
			Attached: x.IsPartition, Unique: x.Unique, ReplicaIdentity: x.ReplicaIdentity,
			Clustered: x.Clustered}
	}
	return catalogfacts.Compare(rank(a), rank(b))
}

func (x Index) protected() bool {
	return x.ConstraintBacked || x.IsPartition || x.ReplicaIdentity || x.Clustered
}

// DuplicateIndexes reports exact duplicates (same table, method, columns,
// operator classes, collations, expressions and predicate) and plain btree
// indexes whose columns are a leading prefix of another index. flagged
// holds the OIDs reported, so other rules can skip them. An index attached
// to a partitioned index is never reported: its parent is, once.
func DuplicateIndexes(idx []Index) ([]Item, map[uint32]bool) {
	flagged := map[uint32]bool{}
	groups := map[string][]Index{}
	var keys []string
	for _, x := range idx {
		if !x.usable() {
			continue
		}
		k := shapeKey(x)
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], x)
	}
	tree := newPartitionTree(idx)
	var out []Item
	for _, k := range keys {
		copies := groups[k]
		if len(copies) < 2 {
			continue
		}
		slices.SortFunc(copies, keepRank)
		for i := len(copies) - 1; i > 0; i-- {
			dup := copies[i]
			if dup.protected() || dup.Options != nil &&
				!catalogfacts.SafeDuplicate(copies[0].catalog(), dup.catalog()) {
				continue // dropping it means dropping a constraint or its parent
			}
			if dup.Unique && !copies[0].Unique {
				continue // the copy to keep does not enforce its rule
			}
			flagged[dup.OID] = true
			out = append(out, duplicateItem(dup, copies[0], tree.size(dup)))
			if dup.Options != nil {
				for _, member := range copies {
					flagged[member.OID] = true
				}
				break
			}
		}
	}
	return append(out, redundantPrefixes(idx, flagged, tree)...), flagged
}

// duplicateItem reports dup, of size bytes, as a copy of keep.
func duplicateItem(dup, keep Index, size int64) Item {
	return Item{Rule: RuleDuplicateIndex, Severity: SeverityWarning, Object: dup.object(),
		Title: "Duplicate index " + dup.object(),
		Detail: fmt.Sprintf("%s (%s) is identical to %s on %s: same columns, operator "+
			"classes, collations and predicate. Every write maintains both.", dup.object(),
			words.SizeExact(size), keep.object(), qualified(dup.Schema, dup.Table)),
		Recommendation: "Drop the duplicate after checking no query hint or constraint " +
			"names it.",
		SuggestedSQL: dropSQL(dup), Caveat: dropCaveat(dup),
		Evidence: []Evidence{{Source: "pg_index",
			Ref: "pg_index.indkey, indclass, indcollation (indexrelid " + dup.object() + ")",
			Detail: fmt.Sprintf("indkey=%v indclass=%v same as %s", dup.Columns,
				dup.OpClasses, keep.object())}}}
}

// redundantPrefixes reports btree indexes whose columns lead another
// btree index on the same table.
func redundantPrefixes(idx []Index, flagged map[uint32]bool, tree partitionTree) []Item {
	byTable := make(map[uint32][]Index)
	for _, x := range idx {
		byTable[x.TableOID] = append(byTable[x.TableOID], x)
	}
	var out []Item
	for _, a := range idx {
		if !a.usable() || a.AccessMethod != "btree" || a.Options == nil && !plainBtree(a) ||
			a.Unique || a.protected() ||
			flagged[a.OID] {
			continue
		}
		for _, b := range byTable[a.TableOID] {
			if b.OID == a.OID || b.TableOID != a.TableOID || !b.usable() ||
				b.AccessMethod != "btree" || b.Options == nil && b.Predicate != "" || flagged[b.OID] ||
				!isPrefix(a, b) {
				continue
			}
			flagged[a.OID] = true
			if a.Options != nil {
				flagged[b.OID] = true
			}
			out = append(out, Item{Rule: RuleRedundantIndex, Severity: SeverityInfo,
				Object: a.object(), Title: "Redundant index " + a.object(),
				Detail: fmt.Sprintf("The columns of %s (%s) lead %s, which serves the "+
					"same lookups.", a.object(), words.SizeExact(tree.size(a)), b.object()),
				Recommendation: "Drop it unless a query relies on its smaller size.",
				SuggestedSQL:   dropSQL(a), Caveat: dropCaveat(a),
				Evidence: []Evidence{{Source: "pg_index",
					Ref: "pg_index.indkey (indexrelid " + a.object() + ")",
					Detail: fmt.Sprintf("indkey=%v is a prefix of %s indkey=%v",
						a.Columns, b.object(), b.Columns)}}})
			break
		}
	}
	return out
}

// dropSQL drops x; a partitioned index cannot be dropped concurrently.
func dropSQL(x Index) string {
	name := sqlident.Qualified(x.Schema, x.Name)
	if !x.Partitioned {
		return "DROP INDEX CONCURRENTLY " + name + ";"
	}
	return "DROP INDEX " + name + ";"
}

func dropCaveat(x Index) string {
	if x.Partitioned {
		return partitionDropCaveat
	}
	return ""
}

func plainBtree(x Index) bool {
	return x.usable() && x.AccessMethod == "btree" && x.Predicate == "" &&
		x.Expressions == "" && !slices.Contains(x.Columns, 0)
}

// Match columns by attribute number. Do not map a dropped column or an
// expression (0) to a valid ordinary key.
func (x Index) catalog() catalogfacts.Index {
	names := make([]string, len(x.Columns))
	for i, k := range x.Columns {
		if k > 0 {
			names[i] = strconv.Itoa(int(k))
		}
	}
	return catalogfacts.Index{Names: names, Keys: len(x.keys()), AM: x.AccessMethod,
		Options: x.Options, Classes: x.OpClasses, Collations: x.Collations,
		Predicate: x.Predicate, Expressions: x.Expressions, RelOptions: x.RelOptions,
		Unique: x.Unique, Protected: x.protected() || x.Primary, Unready: !x.usable(),
		NullsNotDistinct: x.NullsNotDistinct, Deferred: x.Deferred}
}

// isPrefix reports a's key columns, operator classes and collations
// leading b's key columns. a must have no INCLUDE columns; b's extra key or
// INCLUDE columns serve every lookup a serves. Same-shape copies are exact
// duplicates, reported before this runs.
func isPrefix(a, b Index) bool {
	ak, bk := a.keys(), b.keys()
	n := len(ak)
	if a.Options != nil || b.Options != nil {
		if len(bk)-n > 2 || a.Scans >= 100000 && len(bk)-n > 1 ||
			a.SizeBytes > 0 && b.SizeBytes > 3*a.SizeBytes {
			return false
		}
		return catalogfacts.StrictCover(b.catalog(), a.catalog())
	}
	if n == 0 || a.hasInclude() || n > len(bk) || shapeKey(a) == shapeKey(b) ||
		len(a.OpClasses) < n || len(b.OpClasses) < n || len(a.Collations) < n ||
		len(b.Collations) < n {
		return false
	}
	return slices.Equal(ak, bk[:n]) && slices.Equal(a.OpClasses[:n], b.OpClasses[:n]) &&
		slices.Equal(a.Collations[:n], b.Collations[:n])
}

// NeverScannedIndexes reports indexes with no scans in the statistics
// window. Constraint indexes, invalid ones and those already reported
// (flagged) are skipped. A partitioned index is reported once, when its
// partitions' indexes have no scans in total; those are never reported on
// their own. The caveat states the window: a recent reset, a newer index
// or reads on replicas make zero scans meaningless.
func NeverScannedIndexes(idx []Index, flagged map[uint32]bool, w StatsWindow,
	now time.Time) []Item {
	sev := SeverityInfo
	if statsSince(w, now) != "" && now.Sub(w.Since) >= neverScannedWarnAge {
		sev = SeverityWarning
	}
	tree := newPartitionTree(idx)
	var out []Item
	for _, x := range idx {
		if x.Scans != 0 || !x.usable() || x.Unique || x.Primary || x.protected() ||
			x.IsPartition || flagged[x.OID] {
			continue
		}
		if x.Partitioned {
			if it, ok := neverScannedParent(x, tree, w, sev, now); ok {
				out = append(out, it)
			}
			continue
		}
		out = append(out, Item{Rule: RuleNeverScannedIndex, Severity: sev,
			Object: x.object(), Title: "Index " + x.object() + " was never scanned",
			Detail: fmt.Sprintf("%s on %s (%s) has idx_scan = 0.", x.object(),
				qualified(x.Schema, x.Table), words.SizeExact(x.SizeBytes)),
			Recommendation: "Confirm no replica or rare job uses it, then consider " +
				"dropping it. pg_sage's unused-index rule keeps watching it.",
			StatsSince: statsSince(w, now), Caveat: windowCaveat(w, now),
			Evidence: []Evidence{{Source: "pg_stat_user_indexes",
				Ref: "pg_stat_user_indexes.idx_scan = 0 (indexrelid " + x.object() + ")"}}})
	}
	return out
}

// statsSince keeps an absolute counter start for readers in other time zones.
func statsSince(w StatsWindow, now time.Time) string {
	if !w.Known || w.Since.IsZero() || w.Since.After(now) {
		return ""
	}
	return w.Since.UTC().Format(time.RFC3339Nano)
}

// windowCaveat states what the zero-scan counters cover.
func windowCaveat(w StatsWindow, now time.Time) string {
	const replicas = " Scans on replicas are not counted here, and an index or " +
		"database created later has a shorter window."
	if statsSince(w, now) == "" {
		return "The statistics window is unknown, so zero scans may only mean the " +
			"counters are new." + replicas
	}
	since := "the last statistics reset"
	if w.Source == "server_start" {
		since = "the server started"
	}
	return fmt.Sprintf("Counters cover this server since %s (%s).%s", since,
		words.Duration(now.Sub(w.Since)), replicas)
}

// UnindexedForeignKeys reports foreign keys whose referencing columns lead
// no usable index: every delete or key update on the referenced table
// scans the referencing table. Tables with fewer than minRows estimated
// rows are skipped; never-analyzed tables are reported.
func UnindexedForeignKeys(fks []ForeignKey, idx []Index, minRows float64) []Item {
	var out []Item
	taken := map[string]map[string]bool{}
	for _, x := range idx {
		if taken[x.Schema] == nil {
			taken[x.Schema] = map[string]bool{}
		}
		taken[x.Schema][x.Name] = true
		taken[x.Schema][x.Table] = true
	}
	for _, fk := range fks {
		if fk.TableRows >= 0 && fk.TableRows < minRows {
			continue
		}
		if fkCovered(fk, idx) {
			continue
		}
		if taken[fk.Schema] == nil {
			taken[fk.Schema] = map[string]bool{}
		}
		name := sqlident.AvailableIndexName(fk.Table, fk.ColumnNames, taken[fk.Schema])
		taken[fk.Schema][name] = true
		table := qualified(fk.Schema, fk.Table)
		cols := strings.Join(fk.ColumnNames, ", ")
		quoted := make([]string, len(fk.ColumnNames))
		for i, c := range fk.ColumnNames {
			quoted[i] = sqlident.Ident(c)
		}
		out = append(out, Item{Rule: RuleUnindexedFK, Severity: SeverityWarning,
			Object: table + "." + fk.Name,
			Title:  fmt.Sprintf("Foreign key %s on %s (%s) has no index", fk.Name, table, cols),
			Detail: fmt.Sprintf("No index on %s leads with (%s). Every delete or key update "+
				"on %s scans %s (%s rows) and holds locks longer.", table, cols, fk.RefTable,
				table, rowsText(fk.TableRows)),
			Recommendation: "Create an index on the referencing columns.",
			SuggestedSQL:   fkIndexSQL(fk, name, strings.Join(quoted, ", ")),
			Caveat:         fkIndexCaveat(fk, name),
			Evidence: []Evidence{{Source: "pg_constraint",
				Ref: "pg_constraint.conkey (conname " + fk.Name + ", contype f)",
				Detail: fmt.Sprintf("conkey=%v; no pg_index on %s leads with them",
					fk.Columns, table)}}})
	}
	return out
}

// fkIndexSQL builds the index for fk on its quoted columns; a
// partitioned table cannot build one concurrently.
func fkIndexSQL(fk ForeignKey, name, cols string) string {
	if name == "" {
		return ""
	}
	table := sqlident.Qualified(fk.Schema, fk.Table)
	if !fk.Partitioned {
		return fmt.Sprintf("CREATE INDEX CONCURRENTLY %s ON %s (%s);", sqlident.Ident(name), table, cols)
	}
	return fmt.Sprintf("CREATE INDEX %s ON %s (%s);", sqlident.Ident(name), table, cols)
}

func fkIndexCaveat(fk ForeignKey, name string) string {
	if name == "" {
		return "Check existing relations and choose an available index name."
	}
	if fk.Partitioned {
		return partitionBuildCaveat
	}
	return ""
}

func fkCovered(fk ForeignKey, idx []Index) bool {
	n := len(fk.Columns)
	for _, x := range idx {
		if x.TableOID != fk.TableOID || !x.usable() ||
			!catalogfacts.FKPredicate(x.Predicate, fk.ColumnNames) ||
			len(x.Columns) < n || n == 0 {
			continue
		}
		if !catalogfacts.FKAccessMethod(x.AccessMethod, len(x.Columns)) {
			continue
		}
		if len(x.keys()) < n {
			continue
		}
		if catalogfacts.LeadingSet(fk.Columns, x.keys()) {
			return true
		}
	}
	return false
}
