package analyzer

import (
	"slices"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Never infer identifiers for an earlier observation from a current name lookup.
// Older counter snapshots can identify the index but lack live catalog facts.
func withIndexIdentity(f Finding, index, table, database uint32) Finding {
	if index != 0 {
		f.Detail["drop_index_oid"] = int64(index)
	}
	if table != 0 {
		f.Detail["table_oid"] = int64(table)
	}
	if database != 0 {
		f.Detail["database_oid"] = int64(database)
	}
	return f
}

// A historical sample is still useful for diagnosis. A live catalog page must
// identify the database, owning table and standalone index together.
func missingDropIdentity(idx collector.IndexStats) bool {
	return idx.Facts != nil && idx.ParentIndexOID == 0 &&
		(idx.IndexRelID == 0 || idx.TableOID == 0 || idx.DatabaseOID == 0)
}

// The operator's suppression key is schema.name. Two distinct qualified names
// can flatten to that same string. Neither gets to borrow the other's decision.
func unambiguousDrops(s *collector.Snapshot, findings []Finding) []Finding {
	if len(findings) == 0 {
		return findings
	}
	counts := make(map[string]int, len(findings))
	for _, f := range findings {
		counts[f.ObjectIdentifier] = 0
		if keep, ok := f.Detail["keep_index"].(string); ok {
			counts[keep] = 0
		}
	}
	note := func(schema, name string) {
		if _, ok := counts[schema+"."+name]; ok {
			counts[schema+"."+name]++
		}
	}
	for _, idx := range s.Indexes {
		note(idx.SchemaName, idx.IndexRelName)
	}
	for _, pi := range s.PartitionedIndexes {
		note(pi.SchemaName, pi.IndexRelName)
	}
	return slices.DeleteFunc(findings, func(f Finding) bool {
		keep, ok := f.Detail["keep_index"].(string)
		return counts[f.ObjectIdentifier] != 1 || ok && counts[keep] != 1
	})
}
