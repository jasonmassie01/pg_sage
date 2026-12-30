package snapstore

import (
	"strings"
	"testing"
	"time"
)

func TestAgePairBatchRollback(t *testing.T) {
	// Every increment is distinct across the 128-slot boundary. Reusing any slot
	// changes the patch. The retry stays close to the committed checkpoint.
	const n = 129
	var full, checkpoint, rejected, retry, inserts [n]int
	for i := range full {
		full[i] = 1000 + i
		checkpoint[i] = full[i] + i + 1
		rejected[i] = full[i] + 3*(i+1)
		retry[i] = checkpoint[i] + 7
	}
	retry[127]++
	retry[128] += 2
	doc := func(ages [n]int) []byte { return tablesDoc(ages[:], inserts[:]) }
	base := ageTables(t, doc(full), nil)
	mid := ageTables(t, doc(checkpoint), base)
	checkAgeDelta(t, base, mid)
	checkAgeDelta(t, mid, ageTables(t, doc(retry), mid))

	pool, ctx := requireDB(t)
	w := NewWriter()
	write := func(step int, ages [n]int, extra ...Row) error {
		rows := append([]Row{{Category: "tables", Data: doc(ages)}}, extra...)
		return w.Persist(ctx, pool, t0.Add(time.Duration(step)*time.Minute), rows)
	}
	if err := write(0, full); err != nil {
		t.Fatal(err)
	}
	if err := write(1, checkpoint); err != nil {
		t.Fatal(err)
	}
	err := write(2, rejected, Row{Category: "system", Data: []byte("{")})
	if err == nil || !strings.Contains(err.Error(), "system") ||
		len(storedRows(t, ctx, pool, "tables")) != 2 {
		t.Fatalf("expected system failure and rollback of the replacement checkpoint, got %v", err)
	}
	if err := write(3, retry); err != nil {
		t.Fatal(err)
	}
	got := storedRows(t, ctx, pool, "tables")
	if len(got) != 3 || got[0].baseID != nil ||
		got[1].baseID == nil || *got[1].baseID != got[0].id ||
		got[2].baseID == nil || *got[2].baseID != got[1].id ||
		got[0].data != canonical(t, ctx, pool, doc(full)) ||
		got[1].data != canonical(t, ctx, pool, doc(checkpoint)) ||
		got[2].data != canonical(t, ctx, pool, doc(retry)) {
		t.Fatal("wrong base chain or reconstructed snapshot after retry")
	}
}
