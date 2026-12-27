package snapstore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// fieldChange is one field of a paired element whose text differs from the
// base's; had is false when the base element lacks the field.
type fieldChange struct {
	name          string
	before, after json.RawMessage
	had           bool
}

// pair is an element of the document found in the base, with the fields
// that differ. Identical texts have none, and are never compared by field:
// most elements of a catalog document are identical cycle to cycle.
type pair struct {
	base, cur int
	changes   []fieldChange
}

// pairUp pairs cur's elements with base's, in cur's order. It fails with
// errNotEncodable when an element lost a field (a patch cannot delete).
func pairUp(base, cur *catalog) ([]pair, error) {
	texts := len(base.raw) == len(base.items) && len(cur.raw) == len(cur.items)
	pairs := make([]pair, 0, len(cur.items))
	for i, k := range cur.keys {
		j, ok := base.pos[k]
		if !ok {
			continue
		}
		p := pair{base: j, cur: i}
		if !texts || !bytes.Equal(base.raw[j], cur.raw[i]) {
			var err error
			if p.changes, err = changesOf(base.items[j], cur.items[i]); err != nil {
				return nil, fmt.Errorf("element %q: %w", k, err)
			}
		}
		pairs = append(pairs, p)
	}
	return pairs, nil
}

// changesOf lists the fields of after that differ from before.
func changesOf(before, after map[string]json.RawMessage) ([]fieldChange, error) {
	var changes []fieldChange
	shared := 0
	for f, v := range after {
		b, had := before[f]
		if had {
			shared++
			if bytes.Equal(b, v) {
				continue
			}
		}
		changes = append(changes, fieldChange{name: f, before: b, after: v, had: had})
	}
	if shared == len(before) {
		return changes, nil
	}
	var lost []string
	for f := range before {
		if _, ok := after[f]; !ok {
			lost = append(lost, f)
		}
	}
	sort.Strings(lost)
	return nil, fmt.Errorf("%w: fields removed: %s", errNotEncodable, strings.Join(lost, ", "))
}

// changed reports whether field f is one of p's changes.
func (p pair) changed(f string) bool {
	for i := range p.changes {
		if p.changes[i].name == f {
			return true
		}
	}
	return false
}

// patchFor returns what p's element still needs once the global increments
// g are applied: integer fields as increments, every other field as its
// value. A field that did not change needs its global increment undone.
func patchFor(p pair, item, g map[string]json.RawMessage) (
	values, incs map[string]json.RawMessage) {
	for _, c := range p.changes {
		b := c.before
		if c.had && g[c.name] != nil && isPlainInteger(b) {
			b = add(b, g[c.name])
		}
		if c.had && bytes.Equal(b, c.after) {
			continue
		}
		if inc, ok := increment(b, c.after); c.had && ok {
			incs = setField(incs, c.name, inc)
			continue
		}
		values = setField(values, c.name, c.after)
	}
	for f, moved := range g {
		b, ok := item[f]
		if !ok || !isPlainInteger(b) || p.changed(f) {
			continue
		}
		if inc, ok := increment(add(b, moved), b); ok {
			incs = setField(incs, f, inc)
		}
	}
	return values, incs
}
