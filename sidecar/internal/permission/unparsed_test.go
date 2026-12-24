package permission_test

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/permission"
)

// TestWithoutParser walks every action with every combination of facts and
// compares with the list written out here: upkeep of one table, plain indexes
// and the fixed statement for a session, each exactly as pg_sage writes it.
func TestWithoutParser(t *testing.T) {
	const rendered, oneTable, index, fixed = 1, 2, 4 | 8 | 16 | 32 | 64, 128
	needs := map[string]int{"vacuum_table": oneTable, "analyze_table": oneTable,
		"create_index_concurrently": index, "revert_created_index": index,
		"restore_dropped_index": index, "terminate_backend": fixed, "cancel_backend": fixed}
	accepted := 0
	for _, name := range append([]string{"", "drop_database"}, registry...) {
		for bits := range 256 {
			got := permission.ValidWithoutParser(permission.Statement{ActionType: name,
				Rendered: bits&rendered != 0, OneTable: bits&oneTable != 0,
				PlainColumns: bits&4 != 0, KnownMethod: bits&8 != 0,
				NoPredicate: bits&16 != 0, NoExpression: bits&32 != 0,
				NotUnique: bits&64 != 0, Fixed: bits&fixed != 0})
			need, listed := needs[name]
			want := listed && bits&rendered != 0 && bits&need == need
			if got != want {
				t.Errorf("%q with facts %08b: %v, want %v", name, bits, got, want)
			}
			if got {
				accepted++
			}
		}
	}
	if accepted != 2*64+3*4+2*64 {
		t.Errorf("%d combinations accepted, want 268", accepted)
	}
}
