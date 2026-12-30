package analyzer

import (
	"cmp"
	"slices"

	"github.com/pg-sage/sidecar/internal/catalogfacts"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/sanitize"
)

// A partitioned index has no pg_stat_user_indexes row. Compare each pair
// of physical indexes on the same leaf, including their operator classes,
// INCLUDE columns and ordering. An unreadable leaf vetoes the whole plan.
type indexTree struct {
	parent  collector.PartitionedIndex
	leaves  map[tableKey]*catalogfacts.Index
	blocked bool
}

func partitionCopies(s *collector.Snapshot) []Finding {
	if len(s.PartitionedIndexes) < 2 || !partitionsKnown(s) ||
		!s.Available("indexes") || !s.Available("foreign_keys") {
		return nil
	}
	r := newPartitionRollup(s)
	fk := buildFKRequirements(s)
	byOID := make(map[uint32]*indexTree)
	var trees []*indexTree
	for _, p := range s.PartitionedIndexes {
		if p.ParentIndexOID != 0 || !p.IsValid || p.IndexDef == "" || p.IsPrimary ||
			p.IsUnique || isSystemSchema(p.SchemaName) {
			continue
		}
		t := &indexTree{parent: p, leaves: make(map[tableKey]*catalogfacts.Index)}
		byOID[p.IndexRelID] = t
		trees = append(trees, t)
	}
	for _, idx := range s.Indexes {
		if idx.ParentIndexOID == 0 {
			continue
		}
		p, ok := r.top(idx.ParentIndexOID)
		t := byOID[p.IndexRelID]
		if !ok || t == nil {
			continue
		}
		key := tableKey{idx.SchemaName, idx.RelName}
		if !idx.IsValid || idx.Facts == nil || idx.Facts.Pinned() || idx.IsUnique ||
			idx.IndexDef == "" || t.leaves[key] != nil || indexSupportsFKRequirement(idx, fk) {
			t.blocked = true
		}
		t.leaves[key] = idx.Facts
	}
	return duplicateTrees(trees)
}

func sameTree(a, b *indexTree) bool {
	if a.blocked || b.blocked || len(a.leaves) == 0 || len(a.leaves) != len(b.leaves) ||
		a.parent.SchemaName != b.parent.SchemaName || a.parent.RelName != b.parent.RelName {
		return false
	}
	for key, x := range a.leaves {
		y := b.leaves[key]
		if x == nil || y == nil || !catalogfacts.SafeDuplicate(*x, *y) {
			return false
		}
	}
	return true
}

func duplicateTrees(trees []*indexTree) []Finding {
	slices.SortFunc(trees, func(a, b *indexTree) int {
		return cmp.Compare(a.parent.IndexRelID, b.parent.IndexRelID)
	})
	groups := make(map[tableKey][]*indexTree)
	var out []Finding
	for _, tree := range trees {
		key := tableKey{tree.parent.SchemaName, tree.parent.RelName}
		groups[key] = append(groups[key], tree)
	}
	for _, a := range trees {
		if a.blocked {
			continue
		}
		group := groups[tableKey{a.parent.SchemaName, a.parent.RelName}]
		chosen := false
		for j := len(group) - 1; j >= 0 && group[j] != a; j-- {
			b := group[j]
			if !sameTree(a, b) {
				continue
			}
			b.blocked = true
			if !chosen {
				out = append(out, partitionCopyPlan(a.parent, b.parent))
				chosen = true
			}
		}
	}
	return out
}

func partitionCopyPlan(keep, drop collector.PartitionedIndex) Finding {
	first := keep.SchemaName + "." + keep.IndexRelName
	last := drop.SchemaName + "." + drop.IndexRelName
	name := sanitize.QuoteQualifiedName(drop.SchemaName, drop.IndexRelName)
	f := Finding{
		Category: "duplicate_index", Severity: "info", ObjectType: "index", ObjectIdentifier: last,
		Title:      "Partitioned index " + last + " duplicates " + first,
		ActionRisk: "high_risk",
		Recommendation: "Keep " + first + ". During a quiet window, review the locks and remove " +
			last + " in a transaction. Dropping the parent locks every partition.",
		Detail: map[string]any{
			"drop_index": last, "drop_def": drop.IndexDef,
			"keep_index": first, "keep_index_oid": int64(keep.IndexRelID), "keep_def": keep.IndexDef,
			"partitioned_index": true, DetailApprovalRequired: rollupApproval,
			"manual_sql": "SET LOCAL lock_timeout = '2s'; DROP INDEX " + name + ";",
		},
	}
	return withIndexIdentity(f, drop.IndexRelID, drop.TableOID, drop.DatabaseOID)
}
