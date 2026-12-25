package api

import (
	"strconv"
	"testing"

	"github.com/pg-sage/sidecar/internal/store"
)

// The mapper copies one registration. No IO or shared state. Database
// integration, mixed tiers, expiry and identity changes use observe_coverage_test.
func TestDBRecordToMapInventoryTier(t *testing.T) {
	for _, tc := range []struct {
		tier    string
		id      int
		enabled bool
	}{
		{store.TierFull, 1, true}, {store.TierObserveOnly, 2, true},
		{store.TierObserveOnly, 3, false}, {"invalid", -1, false}, {"", 0, false},
	} {
		t.Run(tc.tier+strconv.Itoa(tc.id), func(t *testing.T) {
			rec := dummyRecord()
			rec.ID, rec.Enabled, rec.Tier = tc.id, tc.enabled, tc.tier
			m := dbRecordToMap(rec)
			if m["id"] != tc.id || m["enabled"] != tc.enabled || m["name"] != rec.Name {
				t.Fatalf("existing registration fields changed for id %d", tc.id)
			}
			if !store.ValidTier(tc.tier) || tc.id < 1 {
				if m["tier"] != nil || m["id_text"] != nil {
					t.Fatal("invalid registration presented with an authoritative identity")
				}
				return
			}
			if m["tier"] != tc.tier || m["id_text"] != strconv.Itoa(tc.id) {
				t.Fatalf("lost registration %d tier %q", tc.id, tc.tier)
			}
		})
	}
}
