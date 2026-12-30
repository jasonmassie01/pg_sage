package snapstore

import (
	"bytes"
	"testing"
	"time"
)

// Warm the writer using the same base transition as a successful commit.
// Rollback, concurrent calls and SQL reconstruction are exercised in writer_db_test.go
// and golden_db_test.go. Keep allocation counts serial.
func committedCatalog(t testing.TB, category string, data []byte) *Writer {
	t.Helper()
	w := NewWriter()
	p, err := w.plan(category, data, t0)
	if err != nil || p.next == nil || p.next.list == nil || !bytes.Equal(p.payload, data) {
		t.Fatalf("invalid starting keyframe for %s: %v", category, err)
	}
	p.next.id = 17
	w.advance(category, p)
	return w
}

func TestPlanRepeatAllocationCost(t *testing.T) {
	input := reuseDoc(512, nil)
	w := committedCatalog(t, "indexes", input)
	for _, tc := range []struct {
		name   string
		data   []byte
		budget float64
	}{
		{"new bytes, identical content", bytes.Clone(input), 32},
		{"last counter changed", reuseDoc(512, map[int]int{511: 2}), 128},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh, err := parseCatalog(tc.data, keyFields["indexes"], nil)
			if err != nil {
				t.Fatal(err)
			}
			want, err := referenceDelta(w.bases["indexes"].full.list, fresh)
			if err != nil {
				t.Fatal(err)
			}
			n := testing.AllocsPerRun(8, func() {
				p, err := w.plan("indexes", tc.data, t0.Add(time.Minute))
				if err != nil || p.baseID != 17 || !bytes.Equal(p.payload, want) {
					t.Fatalf("base %d, payload %s, error %v, want 17 and %s",
						p.baseID, p.payload, err, want)
				}
			})
			if n > tc.budget {
				t.Errorf("repeated 512-row plan took %.0f allocations, budget %.0f", n, tc.budget)
			}
		})
	}
}

func TestPlanRepeatKeepsValidationAndLifetime(t *testing.T) {
	input := reuseDoc(100, nil)
	w := committedCatalog(t, "indexes", input)
	got, err := w.plan("indexes", bytes.Clone(input), t0.Add(time.Minute))
	if err != nil || got.checkpoint == nil || got.baseID != 17 || string(got.payload) != `{"n":100}` {
		t.Fatalf("unchanged checkpoint = %+v, error %v", got, err)
	}
	got.checkpoint.id = 18
	w.advance("indexes", got)
	bad := bytes.Clone(input)
	bad[len(bad)-1] = '{'
	full, err := w.plan("indexes", bad, t0.Add(2*time.Minute))
	if err != nil || full.next == nil || full.next.list != nil || !bytes.Equal(full.payload, bad) {
		t.Fatalf("malformed near-match reused a base or changed payload, error %v", err)
	}
	fresh, err := w.plan("indexes", bytes.Clone(input), t0.Add(keyframeMaxAge))
	if err != nil || fresh.baseID != 0 || fresh.next == nil || !bytes.Equal(fresh.payload, input) {
		t.Fatalf("expired keyframe still used, base %d error %v", fresh.baseID, err)
	}
}

func BenchmarkPlanRepeat(b *testing.B) {
	input := reuseDoc(15000, nil)
	doc, aged := benchTables(5000)
	for _, tc := range []struct {
		name, category string
		base, next     []byte
	}{
		{"same", "indexes", input, bytes.Clone(input)},
		{"sparse", "indexes", input, reuseDoc(15000, map[int]int{14999: 2})},
		{"aged", "tables", doc, aged},
	} {
		b.Run(tc.name, func(b *testing.B) {
			w := committedCatalog(b, tc.category, tc.base)
			b.ReportAllocs()
			for b.Loop() {
				p, err := w.plan(tc.category, tc.next, t0.Add(time.Minute))
				if err != nil || p.baseID != 17 || len(p.payload) == 0 {
					b.Fatalf("snapshot plan failed, base=%d error=%v", p.baseID, err)
				}
			}
		})
	}
}
