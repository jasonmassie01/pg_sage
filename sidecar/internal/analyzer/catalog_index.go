package analyzer

import (
	"slices"

	"github.com/pg-sage/sidecar/internal/catalogfacts"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Replay of pre-catalog snapshots keeps its original definition parser.
// Live snapshots always carry facts from the same catalog page as the OID.
func indexParts(idx collector.IndexStats) ParsedIndex {
	x := idx.Facts
	if x == nil {
		return ParseIndexDef(idx.IndexDef)
	}
	if len(x.UsableKeys()) == 0 {
		return ParsedIndex{}
	}
	return ParsedIndex{Schema: idx.SchemaName, Table: idx.RelName, Name: idx.IndexRelName,
		Columns: x.UsableKeys(), IncludeCols: x.Names[x.Keys:], WhereClause: x.Predicate,
		IndexType: x.AM}
}

type partialGroup []ParsedIndex

func partialIndexes(s *collector.Snapshot) map[tableKey]partialGroup {
	groups := make(map[tableKey]partialGroup)
	for _, idx := range s.Indexes {
		if !idx.IsValid {
			continue
		}
		p := indexParts(idx)
		if p.WhereClause == "" {
			continue
		}
		if p.Schema == "" {
			p.Schema = idx.SchemaName
		}
		k := tableKey{p.Schema, p.Table}
		groups[k] = append(groups[k], p)
	}
	return groups
}

func (g partialGroup) covers(cols []string) bool {
	for _, p := range g {
		if catalogfacts.SupportsFK(p.IndexType, p.WhereClause, p.Columns, cols) {
			return true
		}
	}
	return false
}

func keepRankOf(x collector.IndexStats) catalogfacts.Rank {
	r := catalogfacts.Rank{OID: x.IndexRelID, Primary: x.IsPrimary,
		Attached: x.ParentIndexOID != 0, Unique: x.IsUnique}
	if f := x.Facts; f != nil {
		r.Protected = f.Protected
		r.Clustered = f.Clustered
		r.ReplicaIdentity = f.ReplicaIdentity
	}
	return r
}

func exactCopy(a, b duplicateIndexCandidate) bool {
	x, y := a.info.Facts, b.info.Facts
	if x == nil && y == nil {
		return IsDuplicate(a.parsed, b.parsed)
	}
	return x != nil && y != nil && catalogfacts.SameIndex(*x, *y)
}

func pinnedDuplicate(keep, drop duplicateIndexCandidate) bool {
	x, y := keep.info.Facts, drop.info.Facts
	if x == nil || y == nil {
		return isUndroppable(drop.info)
	}
	return drop.info.IsPrimary || drop.info.ParentIndexOID != 0 ||
		!catalogfacts.SafeDuplicate(*x, *y)
}

func coveredCopy(sub, sup duplicateIndexCandidate) bool {
	x, y := sub.info.Facts, sup.info.Facts
	if x == nil && y == nil {
		return IsSubset(sub.parsed, sup.parsed)
	}
	return x != nil && y != nil && catalogfacts.StrictCover(*y, *x)
}

// One drop per group, always starting at the newest disposable copy.
// Reserve both sides before considering any leading prefix. A prefix
// decision may not nominate a keeper that another decision removes.
func catalogChoices(group []duplicateIndexCandidate) []Finding {
	slices.SortStableFunc(group, compareKeepRank)
	taken := make(map[string]bool)
	var out []Finding
	for i, a := range group {
		if taken[a.info.IndexRelName] {
			continue
		}
		chosen := false
		for j := len(group) - 1; j > i; j-- {
			b := group[j]
			if !exactCopy(a, b) {
				continue
			}
			taken[a.info.IndexRelName] = true
			taken[b.info.IndexRelName] = true
			if chosen || pinnedDuplicate(a, b) || b.info.IndexDef == "" {
				continue
			}
			out = appendPairFinding(out, map[string]bool{}, a, b)
			chosen = true
		}
	}
	for _, a := range group {
		if taken[a.info.IndexRelName] || isUndroppable(a.info) || a.info.IndexDef == "" {
			continue
		}
		var best *duplicateIndexCandidate
		for _, b := range group {
			if taken[b.info.IndexRelName] || !coveredCopy(a, b) ||
				!subsetWorthDropping(a.parsed, b.parsed, a.info, b.info) {
				continue
			}
			if best == nil || b.info.IndexBytes < best.info.IndexBytes {
				best = &b
			}
		}
		if best == nil {
			continue
		}
		out = appendPairFinding(out, map[string]bool{}, a, *best)
		taken[a.info.IndexRelName] = true
		taken[best.info.IndexRelName] = true
	}
	return out
}
