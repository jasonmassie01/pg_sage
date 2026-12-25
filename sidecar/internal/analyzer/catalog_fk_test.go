package analyzer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/catalogfacts"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Pure snapshot decisions. Live data and race coverage use the catalog fixture.
func TestCatalogFKCoverage(t *testing.T) {
	x := collector.IndexStats{SchemaName: "app", RelName: "t", IsValid: true,
		Facts: &catalogfacts.Index{Names: []string{"parent", "other"}, Keys: 1, AM: "btree"}}
	if !indexCoversRequirement(x, []string{"parent"}, "app", "t") ||
		indexCoversRequirement(x, []string{"other"}, "app", "t") {
		t.Fatal("wrong FK support from key or INCLUDE")
	}
	x.Facts.Predicate = "(other IS NOT NULL)"
	if indexCoversRequirement(x, []string{"parent"}, "app", "t") {
		t.Fatal("partial index omits rows the FK needs")
	}
	x.Facts.Predicate = ""
	x.Facts.AM = "brin"
	if indexCoversRequirement(x, []string{"parent"}, "app", "t") {
		t.Fatal("lossy index treated as support")
	}
}
