package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

// Per-call state only. Live rollups are covered in rules_partition_index_db_test.
func TestUnusedIndexPreservesBothCopiesAfterColdStart(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Analyzer.UnusedIndexWindowDays = 7
	mk := func(name string, oid uint32, column string) collector.IndexStats {
		return collector.IndexStats{
			SchemaName: "app", RelName: "orders", IndexRelName: name, IndexRelID: oid,
			IndexBytes: 24 << 20, IndexType: "btree", IsValid: true, IdxScan: 1,
			IndexDef: "CREATE INDEX " + name + " ON app.orders USING btree (" + column + ")",
		}
	}
	s := &collector.Snapshot{Indexes: []collector.IndexStats{
		mk("recent", 105, "tenant"), mk("legacy", 0, "date"),
		mk("first", 17, "amount"), mk("second", 19, "amount"),
	}}
	extras := defaultExtras()
	if got := ruleUnusedIndexes(s, nil, cfg, extras); len(got) != 0 {
		t.Fatalf("every index was in use, got %v", identsOf(got))
	}
	old := time.Now().Add(-8 * 24 * time.Hour)
	for i := 1; i < len(s.Indexes); i++ {
		s.Indexes[i].LastIdxScan = &old
	}
	if got := ruleDuplicateIndexes(s, nil, cfg, extras); len(got) != 1 {
		t.Fatalf("fixture should have one duplicate, got %v", identsOf(got))
	}
	got := ruleUnusedIndexes(s, nil, cfg, extras)
	if len(got) != 1 || got[0].ObjectIdentifier != "app.legacy" {
		t.Fatalf("reserved or recent index entered the unused queue: %v", identsOf(got))
	}
	s.Indexes = s.Indexes[:3]
	got = ruleUnusedIndexes(s, nil, cfg, extras)
	if len(got) != 2 || got[1].ObjectIdentifier != "app.first" {
		t.Fatalf("stale reservation after removing the copy: %v", identsOf(got))
	}
}
