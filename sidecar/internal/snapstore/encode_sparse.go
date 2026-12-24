package snapstore

import (
	"bytes"
	"encoding/json"
	"slices"
)

// A nil subset visits every field. An empty, non-nil subset means no paired
// element changed. New and removed elements are handled by encodeDelta.
type fieldSubset []string

// Only a field that differs somewhere can earn a nonzero global increment
// or a patch. Still visit that field on every pair, including identical
// elements, for zero votes, exponent exclusions and compensating patches.
func changedFields(base, cur *catalog) fieldSubset {
	if base.object || len(base.raw) != len(base.items) || len(cur.raw) != len(cur.items) {
		return nil
	}
	fields := fieldSubset{}
	for i, k := range cur.keys {
		j, paired := base.pos[k]
		if !paired || bytes.Equal(base.raw[j], cur.raw[i]) {
			continue
		}
		before, after := base.items[j], cur.items[i]
		if len(before) != len(after) {
			return nil
		}
		for name, b := range before {
			v, ok := after[name]
			if !ok {
				return nil
			}
			if !bytes.Equal(b, v) && !slices.Contains(fields, name) {
				// Bound the per-row work even when each row has unique fields.
				if len(fields) == 8 {
					return nil
				}
				fields = append(fields, name)
			}
		}
	}
	return fields
}

func (fields fieldSubset) visit(
	item map[string]json.RawMessage, fn func(string, json.RawMessage),
) {
	if fields == nil {
		for f, v := range item {
			fn(f, v)
		}
		return
	}
	for _, f := range fields {
		if v, ok := item[f]; ok {
			fn(f, v)
		}
	}
}
