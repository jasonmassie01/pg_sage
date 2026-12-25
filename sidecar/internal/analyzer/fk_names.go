package analyzer

import (
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/sqlident"
)

// pg_class names are shared across table and index kinds within a schema.
// A later catalog change is still caught by CREATE without IF NOT EXISTS.
type fkNames map[string]map[string]bool

func newFKNames(s *collector.Snapshot) fkNames {
	names := fkNames{}
	for _, t := range s.Tables {
		names.reserve(t.SchemaName, t.RelName)
	}
	for _, x := range s.Indexes {
		names.reserve(x.SchemaName, x.IndexRelName)
	}
	for _, x := range s.PartitionedIndexes {
		names.reserve(x.SchemaName, x.IndexRelName)
	}
	return names
}

func (n fkNames) reserve(schema, name string) {
	if n[schema] == nil {
		n[schema] = map[string]bool{}
	}
	n[schema][name] = true
}

func (n fkNames) next(t tableKey, cols []string) string {
	name := sqlident.AvailableIndexName(t.table, cols, n[t.schema])
	if name != "" {
		n.reserve(t.schema, name)
	}
	return name
}
