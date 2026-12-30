package snapstore

import (
	"bytes"
	"errors"
	"testing"
)

// pairUp reads immutable catalogs. Keep allocation counts serial. Concurrent commits,
// rollback and SQL reconstruction are covered by writer_db_test.go and golden_db_test.go.
func TestAgePairCost(t *testing.T) {
	const rows = 500
	before, after := benchTables(rows)
	base := ageTables(t, before, nil)
	cur := ageTables(t, after, base)
	var pairs []pair
	var err error
	n := testing.AllocsPerRun(5, func() {
		pairs, err = pairUp(base, cur)
	})
	if err != nil || len(pairs) != rows {
		t.Fatalf("got %d pairs, error %v, want %d", len(pairs), err, rows)
	}
	for i, p := range pairs {
		want := 1
		if i%50 == 0 {
			want++ // benchTables also increments c00 on these rows.
		}
		if p.base != i || p.cur != i || len(p.changes) != want || !p.changed("xid_age") ||
			(want == 2 && !p.changed("c00")) {
			t.Fatalf("row %d paired incorrectly: %+v", i, p)
		}
	}
	checkAgeDelta(t, base, cur)
	// Only one in fifty rows needs multiple changes. Allow generous overhead, but
	// allocating a separate change list on every row defeats the optimization.
	if n >= rows/10 {
		t.Errorf("pairing %d aging tables took %.0f allocations, want below %d", rows, n, rows/10)
	}
}

func ageTables(t *testing.T, data []byte, prev *catalog) *catalog {
	t.Helper()
	c, err := parseCatalog(data, keyFields["tables"], prev)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func checkAgeDelta(t *testing.T, base, cur *catalog) {
	t.Helper()
	want, err := referenceDelta(base, cur)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := encodeDelta(base, cur); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("delta %s, error %v, want %s", got, err, want)
	}
}

func TestAgePairOtherFields(t *testing.T) {
	const row = `{"schemaname":"s","relname":"t",`
	for _, tc := range []struct{ name, from, to string }{
		{"grows", `"xid_age":99,"n":0`, `"xid_age":100,"n":0`},
		{"shrinks", `"xid_age":100`, `"xid_age":-1`},
		{"prefix", `"n":0,"xid_age":7`, `"n":1,"xid_age":8`},
		{"suffix", `"xid_age":7,"n":0`, `"xid_age":8,"n":1`},
		{"added", `"xid_age":7`, `"xid_age":8,"n":0`},
		{"no previous age", `"n":1`, `"n":1,"xid_age":0`},
		{"null", `"xid_age":null`, `"xid_age":0`},
		{"exponent", `"xid_age":1e2`, `"xid_age":101`},
		{"escaped key", `"xid\u005fage":7`, `"xid_age":8`},
		{"shadowed", `"xid_age":7,"xid_age":1`, `"xid_age":8,"xid_age":1`},
		{"nested", `"a":{"xid_age":7},"xid_age":1`, `"a":{"xid_age":8},"xid_age":1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := ageTables(t, list(row+tc.from+"}"), nil)
			cur := ageTables(t, list(row+tc.to+"}"), base)
			checkAgeDelta(t, base, cur)
			cur.raw = nil
			checkAgeDelta(t, base, cur)
		})
	}
}

func TestAgePairFieldLoss(t *testing.T) {
	base, cur := queryPair(t, list(`{"queryid":1,"xid_age":99,"n":0}`),
		list(`{"queryid":1,"xid_age":100}`))
	if got, err := encodeDelta(base, cur); !errors.Is(err, errNotEncodable) || got != nil {
		t.Fatalf("removed n yielded %s, %v, want no delta and errNotEncodable", got, err)
	}
}

func TestAgePairCheckpoint(t *testing.T) {
	const a = `{"schemaname":"s","relname":"a","xid_age":`
	const b = `{"schemaname":"s","relname":"b","xid_age":`
	const c = `{"schemaname":"s","relname":"c","xid_age":`
	full := ageTables(t, list(a+"9}", b+"15}", c+"0}"), nil)
	mid := ageTables(t, list(b+"15}", a+"10}", c+"1}"), full)
	cur := ageTables(t, list(c+"2}", b+"16}", a+"11}"), mid)
	// b moved unchanged before aging. The checkpoint shares its parse with full.
	if !samePointer(full.items[1], mid.items[0]) {
		t.Fatal("expected a reused map with a different raw buffer")
	}
	checkAgeDelta(t, full, cur)
	checkAgeDelta(t, mid, cur)
}
