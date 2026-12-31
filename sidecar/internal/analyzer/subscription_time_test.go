package analyzer

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Model overlapping inventories without a scheduler race. ReadOrder tests
// real persistence. The collector integration test covers an empty inventory.
func TestSubscriptionObservationTimeOverlap(t *testing.T) {
	start := subT0
	priorAt := start.Add(time.Second)
	read := priorAt.Add(time.Second)
	row := signalSub(t, "orders", 31, 6)
	row.ReadAt = &read
	cur := &collector.Snapshot{CollectedAt: read, Subscriptions: []collector.SubscriptionInfo{row},
		SubscriptionsReadAt: &start}
	previous := subscriptionObservation{OID: 31, Apply: 5, At: priorAt}
	for _, offset := range []time.Duration{-time.Second, 0, time.Microsecond} {
		at := priorAt.Add(offset)
		cur.SubscriptionsReadAt = &at
		var plan subscriptionChanges
		var extras RuleExtras
		extras.compareSubscriptions(cur, map[uint32]subscriptionObservation{31: previous}, &plan)
		if offset <= 0 {
			if plan.loadErr == nil || !strings.Contains(plan.loadErr.Error(), "stale") ||
				len(plan.changed) != 0 {
				t.Errorf("late row overrode older inventory at %v: %v", offset, plan.loadErr)
			}
			continue
		}
		got := plan.changed[subscriptionKey(row)]
		if plan.loadErr != nil || got.Apply != 6 || !got.At.Equal(at) || !got.Previous.Equal(priorAt) {
			t.Errorf("changed counter lost inventory time: %+v (%v)", got, plan.loadErr)
		}
	}
}
