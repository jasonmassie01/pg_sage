package sqlident

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Each call reads its own snapshot. No connection or state transitions are involved.
func TestIndexNameAvoidsCollisions(t *testing.T) {
	table := strings.Repeat("界", 20)
	cols := []string{"foreign_key"}
	base := IndexName(table, cols)
	if !strings.HasSuffix(base, "_fk_idx") || len(base) > 63 || !utf8.ValidString(base) {
		t.Fatalf("base=%q", base)
	}
	taken := map[string]bool{base: true}
	next := AvailableIndexName(table, cols, taken)
	if !strings.HasSuffix(next, "_2") || len(next) > 63 || !utf8.ValidString(next) {
		t.Fatalf("collision=%q", next)
	}
	if len(taken) != 1 {
		t.Fatalf("input mutated: %v", taken)
	}
	for _, bad := range [][]string{nil, {}, {"a", ""}, {"\x00"}} {
		if got := IndexName(table, bad); got != "" {
			t.Errorf("columns %q gave %q", bad, got)
		}
	}
	if got := AvailableIndexName("", cols, nil); got != "" {
		t.Errorf("empty table: %q", got)
	}
}
