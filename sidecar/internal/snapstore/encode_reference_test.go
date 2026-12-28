package snapstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"testing"
)

// The encoder compares each paired element once and looks up only fields
// that changed somewhere. referenceDelta is the definition it must match
// byte for byte: every field of every pair, visited for the global
// increments and again for the patches.
func referenceDelta(base, cur *catalog) ([]byte, error) {
	d := delta{W: cur.object, N: len(cur.items), G: referenceIncrements(base, cur)}
	order := []int{}
	for i, k := range cur.keys {
		bi, ok := base.pos[k]
		if !ok {
			order = append(order, len(base.items)+len(d.A))
			d.A = append(d.A, cur.items[i])
			continue
		}
		order = append(order, bi)
		for f := range base.items[bi] {
			if _, kept := cur.items[i][f]; !kept {
				return nil, errNotEncodable
			}
		}
		values, incs := map[string]json.RawMessage{}, map[string]json.RawMessage{}
		for f, v := range cur.items[i] {
			b, had := base.items[bi][f]
			if had && d.G[f] != nil && isPlainInteger(b) {
				b = add(b, d.G[f])
			}
			if had && bytes.Equal(b, v) {
				continue
			}
			if inc, ok := increment(b, v); had && ok {
				incs[f] = inc
				continue
			}
			values[f] = v
		}
		d.U, d.I = addPatch(d.U, bi, values), addPatch(d.I, bi, incs)
	}
	if increasing(order) {
		for bi, k := range base.keys {
			if _, kept := cur.pos[k]; !kept {
				d.D = append(d.D, bi)
			}
		}
	} else {
		d.O = order
	}
	return json.Marshal(d)
}

func referenceIncrements(base, cur *catalog) map[string]json.RawMessage {
	counts, exponent := map[string]map[string]int{}, map[string]bool{}
	for bi, item := range base.items {
		ci, ok := cur.pos[base.keys[bi]]
		if !ok {
			continue
		}
		for f, b := range item {
			exponent[f] = exponent[f] || exponentNumber(b)
			if inc, ok := increment(b, cur.items[ci][f]); ok {
				if counts[f] == nil {
					counts[f] = map[string]int{}
				}
				counts[f][string(inc)]++
			}
		}
	}
	g := map[string]json.RawMessage{}
	for f, byInc := range counts {
		best, bestN := "", 0
		for inc, n := range byInc {
			if inc != "0" && (n > bestN || n == bestN && inc < best) {
				best, bestN = inc, n
			}
		}
		if bestN > byInc["0"] && !exponent[f] {
			g[f] = json.RawMessage(best)
		}
	}
	return g
}

var referenceValues = []string{"0", "-0", "1", "2", "7", "1e2", "-3.2", "999999999999999999",
	"9999999999999999999999", "null", "true", `"q"`, `[1,2]`, `{"k":2}`}

// referencePair writes one element twice: before, and after a cycle in
// which shared counters usually move alike (step) and others at random.
func referencePair(rng *rand.Rand, id, width, step int) (string, string) {
	first, next := fmt.Sprintf(`{"queryid":%d`, id), fmt.Sprintf(`{"queryid":%d`, id)
	for j := range width {
		v := referenceValues[rng.Intn(len(referenceValues))]
		w := v
		switch roll := rng.Intn(10); {
		case j%3 == 0 && roll < 8:
			n := rng.Intn(50)
			v, w = fmt.Sprint(n), fmt.Sprint(n+step)
		case roll < 3:
			w = referenceValues[rng.Intn(len(referenceValues))]
		}
		if rng.Intn(12) > 0 {
			first += fmt.Sprintf(`,"n%d":%s`, j, v)
		}
		if rng.Intn(200) > 0 {
			next += fmt.Sprintf(`,"n%d":%s`, j, w)
		}
	}
	return first + "}", next + "}"
}

func TestEncodeDeltaMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(271))
	var encoded, refused, global, corrected int
	for trial := range 2500 {
		var before, after []string
		width, step := 1+rng.Intn(14), rng.Intn(4)
		for id := range 1 + rng.Intn(25) {
			first, next := referencePair(rng, id, width, step)
			if rng.Intn(4) == 0 {
				next = first // an identical text
			}
			if rng.Intn(9) > 0 {
				before = append(before, first)
			}
			if rng.Intn(9) > 0 {
				after = append(after, next)
			}
		}
		if rng.Intn(3) == 0 {
			rng.Shuffle(len(after), func(i, j int) { after[i], after[j] = after[j], after[i] })
		}
		base, cur := queryPair(t, list(before...), list(after...))
		want, wantErr := referenceDelta(base, cur)
		got, err := encodeDelta(base, cur)
		if errors.Is(wantErr, errNotEncodable) != errors.Is(err, errNotEncodable) ||
			!bytes.Equal(got, want) {
			t.Fatalf("trial %d:\ngot  %s, %v\nwant %s, %v\nbase %s\ncur  %s", trial, got, err,
				want, wantErr, list(before...), list(after...))
		}
		if err != nil {
			refused++
			continue
		}
		encoded++
		var d delta
		if err := json.Unmarshal(got, &d); err != nil {
			t.Fatal(err)
		}
		if len(d.G) > 0 {
			global++
			if len(d.I) > 0 {
				corrected++
			}
		}
	}
	// The comparison means something only if the documents reach every path.
	if encoded < 500 || refused < 50 || global < 200 || corrected < 100 {
		t.Fatalf("too few cases: encoded %d, refused %d, global %d, corrected %d",
			encoded, refused, global, corrected)
	}
}

func TestEncodeDeltaObjectMatchesReference(t *testing.T) {
	parse := func(doc string) *catalog {
		c, err := parseObject([]byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	base := parse(`{"a":1,"b":"x","c":[1],"d":4}`)
	for _, doc := range []string{`{"a":1,"b":"x","c":[1],"d":4}`, `{"a":3,"b":"y","c":[1],"d":4}`,
		`{"a":3,"b":"x","c":[1],"d":6,"e":null}`} {
		cur := parse(doc)
		want, err := referenceDelta(base, cur)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := encodeDelta(base, cur); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s: got %s, %v, want %s", doc, got, err, want)
		}
	}
}
