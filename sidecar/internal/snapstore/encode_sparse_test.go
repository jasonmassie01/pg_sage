package snapstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// The encoder reads immutable inputs. The concurrent writer and SQL reconstruction
// paths are exercised by writer_db_test.go and golden_db_test.go.
func TestDeltaSparsePairs(t *testing.T) {
	row := func(id, value string) string {
		return fmt.Sprintf(`{"queryid":%q,"n":%s}`, id, value)
	}
	a, b, c := row("a", "10"), row("b", "20"), row("c", "30")
	x, y := `{"queryid":"x"}`, row("y", "null")
	tests := []struct {
		name      string
		base, cur []byte
		want      string
	}{
		{"moved and replaced", list(a, b, c), list(c, x, a),
			`{"n":3,"a":[{"queryid":"x"}],"o":[2,3,0]}`},
		{"unchanged tie", list(a, b, x), list(row("a", "12"), b, x),
			`{"n":3,"i":{"0":{"n":2}}}`},
		{"zero correction", list(a, b, c, x, y), list(c, row("a", "12"), row("b", "22"), y, x),
			`{"n":5,"g":{"n":2},"i":{"2":{"n":-2}},"o":[2,0,1,4,3]}`},
		{"excluded exponent", list(a, b, row("z", "1e2")), list(row("a", "12"), row("b", "22")),
			`{"n":2,"g":{"n":2},"d":[2]}`},
		{"added field", list(a, x), list(a, row("x", "42")),
			`{"n":2,"u":{"1":{"n":42}}}`},
		{"same value different spelling", list(a, b), list(a, `{"n": 20,"queryid": "b"}`),
			`{"n":2}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			base, cur := queryPair(t, tc.base, tc.cur)
			raw, err := encodeDelta(base, cur)
			if err != nil || string(raw) != tc.want {
				t.Fatalf("got %s, %v, want %s", raw, err, tc.want)
			}
		})
	}
}

func queryPair(t *testing.T, before, after []byte) (*catalog, *catalog) {
	t.Helper()
	base, err := parseCatalog(before, keyFields["queries"], nil)
	if err != nil {
		t.Fatal(err)
	}
	cur, err := parseCatalog(after, keyFields["queries"], base)
	if err != nil {
		t.Fatal(err)
	}
	return base, cur
}

func TestDeltaSparseReplacementCannotHideLostFields(t *testing.T) {
	base, cur := queryPair(t, list(`{"queryid":1,"z":4,"a":5}`),
		list(`{"queryid":1,"q":4,"b":5}`))
	got, err := encodeDelta(base, cur)
	if got != nil || !errors.Is(err, errNotEncodable) ||
		!strings.HasSuffix(err.Error(), "fields removed: a, z") {
		t.Fatalf("expected sorted field loss, got %s, %v", got, err)
	}
}

// Without raw text the paired maps alone must yield exactly the same bytes.
func TestDeltaSparseMatchesMapEncoding(t *testing.T) {
	rng := rand.New(rand.NewSource(44))
	values := []string{"0", "-0", "1", "2", "1e2", "-3.2", "999999999999999999999999",
		"null", "true", `"q"`, `[1,2]`, `{"k":2}`}
	for trial := range 300 {
		var before, after []string
		for id := range 20 {
			first, next := fmt.Sprintf(`{"queryid":%d`, id), fmt.Sprintf(`{"queryid":%d`, id)
			for j := range 1 + trial%12 {
				if rng.Intn(5) == 0 {
					continue
				}
				v := values[rng.Intn(len(values))]
				first += fmt.Sprintf(`,"n%d":%s`, j, v)
				if rng.Intn(3) == 0 {
					v = values[rng.Intn(len(values))]
				}
				next += fmt.Sprintf(`,"n%d":%s`, j, v)
			}
			if rng.Intn(7) > 0 {
				before = append(before, first+"}")
			}
			if rng.Intn(7) > 0 {
				after = append(after, next+"}")
			}
		}
		rng.Shuffle(len(after), func(i, j int) { after[i], after[j] = after[j], after[i] })
		base, cur := queryPair(t, list(before...), list(after...))
		got, err := encodeDelta(base, cur)
		base.raw, cur.raw = nil, nil
		want, refErr := encodeDelta(base, cur)
		if err != nil || refErr != nil || !bytes.Equal(got, want) {
			t.Fatalf("trial %d: got %s, %v, want %s, %v", trial, got, err, want, refErr)
		}
	}
}

func BenchmarkDeltaCatalog(b *testing.B) {
	doc, aged := benchTables(5000)
	base, err := parseCatalog(doc, keyFields["tables"], nil)
	if err != nil {
		b.Fatal(err)
	}
	sparse := bytes.ReplaceAll(aged, []byte(`"xid_age":1007`), []byte(`"xid_age":1000`))
	dense := aged
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(dense, &rows); err != nil {
		b.Fatal(err)
	}
	for _, row := range rows {
		for n := range 12 {
			row[fmt.Sprintf("c%02d", n)] = json.RawMessage("-100")
		}
	}
	dense, err = json.Marshal(rows)
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{{"unchanged", doc}, {"sparse", sparse}, {"aged", aged}, {"dense", dense}} {
		cur, err := parseCatalog(tc.data, keyFields["tables"], base)
		if err != nil || len(cur.items) != 5000 {
			b.Fatalf("parse %s: %v", tc.name, err)
		}
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				raw, err := encodeDelta(base, cur)
				if err != nil || len(raw) == 0 {
					b.Fatalf("delta %s: %v", tc.name, err)
				}
			}
		})
	}
}
