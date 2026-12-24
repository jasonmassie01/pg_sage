package analyzer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// The drop of a covered index names the OID of the wider one, so that the
// executor can tell it from another index of that name (CHG-04).
func TestSubsetFindingStoresTheOIDOfTheWiderIndex(t *testing.T) {
	sub := collector.IndexStats{SchemaName: "public", IndexRelName: "n", IndexRelID: 7}
	sup := collector.IndexStats{SchemaName: "public", IndexRelName: "w", IndexRelID: 8}
	d := subsetFinding(sub, sup, "public.n", "public.w").Detail
	if d["superset"] != "public.w" || d["keep_index_oid"] != int64(8) {
		t.Fatalf("subset detail = %v", d)
	}
}
