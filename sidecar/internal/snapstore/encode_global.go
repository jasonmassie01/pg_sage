package snapstore

import (
	"bytes"
	"encoding/json"
)

// globalIncrements picks, per integer field, the increment that most
// paired elements moved by, when more elements moved by it than stayed
// unchanged. Every table's xid_age advances by the same amount each cycle,
// so a tables delta needs one entry for it, not one per table. Elements
// that moved differently carry the difference in i.
//
// A field is never given a global increment when some base element holds
// it as a number in exponent form: jsonb prints such a number as plain
// digits, so the decoder would treat it as an integer and the encoder
// would not.
//
// Only fields that changed somewhere are candidates, and only they are
// looked up in the elements that did not change.
func globalIncrements(base *catalog, pairs []pair) map[string]json.RawMessage {
	var g map[string]json.RawMessage
	for f, byInc := range changedBy(pairs) {
		inc, moved := dominantIncrement(byInc)
		if moved > 0 && outnumbers(base, pairs, f, moved, byInc["0"]) {
			g = setField(g, f, json.RawMessage(inc))
		}
	}
	return g
}

// changedBy counts, per field, the increments of the integers that changed.
// An integer that is only spelled differently (-0 and 0) counts as "0".
func changedBy(pairs []pair) map[string]map[string]int {
	counts := map[string]map[string]int{}
	for _, p := range pairs {
		for _, c := range p.changes {
			inc, ok := increment(c.before, c.after)
			if !c.had || !ok {
				continue
			}
			byInc := counts[c.name]
			if byInc == nil {
				byInc = map[string]int{}
				counts[c.name] = byInc
			}
			byInc[string(inc)]++
		}
	}
	return counts
}

// dominantIncrement returns the most frequent non-zero increment (the
// smallest text on a tie) and how many elements moved by it.
func dominantIncrement(byInc map[string]int) (string, int) {
	best, bestN := "", 0
	for inc, n := range byInc {
		if inc == "0" {
			continue
		}
		if n > bestN || (n == bestN && inc < best) {
			best, bestN = inc, n
		}
	}
	return best, bestN
}

// outnumbers reports whether moved elements are more than those whose
// integer field f stayed the same (still of them are counted already), and
// no base element holds f in exponent form. It stops at the first element
// that decides against f.
func outnumbers(base *catalog, pairs []pair, f string, moved, still int) bool {
	if still >= moved {
		return false
	}
	for _, p := range pairs {
		b, ok := base.items[p.base][f]
		if !ok {
			continue
		}
		if exponentNumber(b) {
			return false
		}
		if isPlainInteger(b) && !p.changed(f) {
			if still++; still >= moved {
				return false
			}
		}
	}
	return true
}

// exponentNumber reports whether raw is a JSON number in exponent form.
func exponentNumber(raw json.RawMessage) bool {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return false
	}
	return bytes.ContainsAny(raw, "eE")
}
