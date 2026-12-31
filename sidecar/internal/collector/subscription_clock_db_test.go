package collector

import (
	"context"
	"testing"
	"time"
)

// Existing projection tests examine the rows in the snapshot without the
// new statement metadata. Keep their view of an empty slice unchanged.
func (c *Collector) collectSubscriptions(ctx context.Context) ([]SubscriptionInfo, error) {
	var s Snapshot
	err := c.subscriptionSnapshot(ctx, &s)
	return s.Subscriptions, err
}

// Keep one timestamp even when no subscriptions exist. The collector must
// remove the empty-row marker before exposing the inventory to the analyzer.
func TestSignalInventorySourceClock(t *testing.T) {
	p := testPool(t)
	v := serverVersion(t, p)
	var before time.Time
	if err := p.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&before); err != nil {
		t.Fatal(err)
	}
	rows, err := p.Query(t.Context(), subscriptionsSQL(v))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("empty read lacks a subscriber timestamp: %v", rows.Err())
	}
	raw, err := rows.Values()
	if err != nil || len(raw) != 16 {
		t.Fatalf("expected one inventory clock row: %d %v", len(raw), err)
	}
	stamp, ok := raw[8].(time.Time)
	start, valid := raw[15].(time.Time)
	if !valid || start.Before(before) || stamp.Before(start) {
		t.Fatalf("expected inventory start between %v and %v, got %v", before, stamp, start)
	}
	if raw[0] != uint32(0) || !ok || stamp.Before(before) || rows.Next() || rows.Err() != nil {
		t.Fatalf("bad empty marker or catalog time: %v %v %v", raw[0], stamp, rows.Err())
	}
	c := New(p, testConfig(), v, noopLog)
	s := &Snapshot{}
	if err := c.replicationHealthSteps()[0].run(t.Context(), s); err != nil ||
		s.Subscriptions == nil || len(s.Subscriptions) != 0 ||
		s.SubscriptionsReadAt == nil || s.SubscriptionsReadAt.Before(before) {
		t.Fatalf("empty inventory marker escaped to the analyzer: %+v %v", s.Subscriptions, err)
	}
}
