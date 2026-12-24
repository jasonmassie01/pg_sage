package analyzer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/recommendation"
)

// Pure snapshot planning. PostgreSQL checks live in the executor tests.
func TestFKUndoBindsToOnlyTheNamedIndex(t *testing.T) {
	snap := twoTenants()
	const name = "orders_customer_id_fk_idx"
	snap.Indexes = append(snap.Indexes, tenantIndex("tenant_a", name, "id", 0))
	for i := 1; i <= 10; i++ {
		fs := ruleMissingFKIndexes(snap, nil, nil, nil)
		if len(fs) != 1 {
			t.Fatalf("round %d: %d findings", i, len(fs))
		}
		f := fs[0]
		if i == 10 {
			if f.RecommendedSQL != "" || f.RollbackSQL != "" ||
				!strings.Contains(f.Recommendation, "name") {
				t.Fatalf("no free name: %+v", f)
			}
			break
		}
		want := name
		if i > 1 {
			want = fmt.Sprintf("%s_%d", name, i)
		}
		undo := `DROP INDEX CONCURRENTLY IF EXISTS "tenant_b"."` + want + `";`
		if f.RollbackSQL != undo ||
			!recommendation.InverseDropsCreatedIndex(f.RecommendedSQL, undo) {
			t.Fatalf("round %d: SQL %q inverse %q, want %q", i, f.RecommendedSQL, f.RollbackSQL, undo)
		}
		snap.Indexes = append(snap.Indexes, tenantIndex("tenant_b", want, "id", 0))
	}
}

func TestFKUndoAvoidsTableAndParentNames(t *testing.T) {
	snap := twoTenants()
	const n = "orders_customer_id_fk_idx"
	snap.Tables = append(snap.Tables, collector.TableStats{SchemaName: "tenant_b", RelName: n})
	snap.PartitionedIndexes = []collector.PartitionedIndex{
		{SchemaName: "tenant_b", IndexRelName: n + "_2"},
	}
	got := ruleMissingFKIndexes(snap, nil, nil, nil)
	if len(got) != 1 || got[0].RollbackSQL !=
		`DROP INDEX CONCURRENTLY IF EXISTS "tenant_b"."orders_customer_id_fk_idx_3";` {
		t.Fatalf("unexpected proposal %+v", got)
	}
}
