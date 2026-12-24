package analyzer

import (
	"slices"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/workload"
)

// Group once per snapshot. A busy fleet can have thousands of keys, so
// parsing every query again for each constraint is expensive.
type fkWorkload map[tableKey][]fkStatement

type fkStatement struct {
	id       int64
	deletion bool
	columns  map[string]bool
}

func fkQueries(snap *collector.Snapshot) fkWorkload {
	byTable := fkWorkload{}
	if len(snap.ForeignKeys) == 0 {
		return byTable
	}
	known := workload.KnownTables(snap)
	for _, q := range snap.Queries {
		if q.QueryID == 0 || workload.Excluded(q.Query) {
			continue
		}
		text := workload.BlankLiteralsAndComments(q.Query)
		verb, columns := fkFilterColumns(text)
		if verb == "insert" || len(columns) == 0 && verb != "delete" {
			continue
		}
		for _, r := range workload.ReferencedTables(q.Query, known) {
			k := tableKey{r.Schema, r.Name}
			byTable[k] = append(byTable[k], fkStatement{q.QueryID, verb == "delete", columns})
		}
	}
	return byTable
}

// A selected column on its own is not a lookup. Comments and literals have
// already been blanked. ReadIdent keeps quoted identifiers case sensitive.
func fkFilterColumns(text string) (string, map[string]bool) {
	columns := map[string]bool{}
	filter := false
	var verb string
	for i := 0; i < len(text); {
		name, next, err := workload.ReadIdent(text, i)
		if err != nil {
			i++
			continue
		}
		quoted := text[i] == '"'
		i = next
		if verb == "" {
			verb = name
		}
		if !quoted {
			switch name {
			case "on", "where", "using":
				filter = true
				continue
			case "order", "group", "returning", "limit", "select":
				filter = false
				continue
			}
		}
		if filter {
			columns[name] = true
		}
	}
	return verb, columns
}

func (w fkWorkload) targets(fk collector.ForeignKey, child, owner tableKey) []int64 {
	ids := []int64{}
	add := func(key tableKey) {
		for _, q := range w[key] {
			for _, column := range fk.Columns {
				if q.columns[column] {
					ids = append(ids, q.id)
					break
				}
			}
		}
	}
	add(child)
	if child != owner {
		add(owner)
	}
	for _, q := range w[tableKey{fk.RefSchema, fk.ReferencedTable}] {
		if q.deletion {
			ids = append(ids, q.id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
