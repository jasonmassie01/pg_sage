package collector

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The catalog and worker rows are statement-local, with no side effects or shared state.
const sizedSubscriptionRows = `
WITH pg_subscription(oid, subname, subenabled, subdbid) AS (
    SELECT id::oid, 'demo_' || id::text, true, d.oid
      FROM pg_catalog.pg_database d CROSS JOIN generate_series(1, $1::int) AS id
     WHERE d.datname = current_database()
), pg_stat_subscription AS (
    SELECT NULL::oid AS subid, NULL::oid AS relid, NULL::int AS pid,
           NULL::pg_lsn AS received_lsn, NULL::pg_lsn AS latest_end_lsn,
           NULL::timestamptz AS latest_end_time, NULL::timestamptz AS last_msg_receipt_time
     WHERE false
)
`

func TestSignalPG19SubscriptionCapacity(t *testing.T) {
	pool := testPool(t)
	for _, n := range []int{199, 200, 201, 1200} {
		rows, err := pool.Query(context.Background(), sizedSubscriptionRows+subscriptionsSQL(140000), n)
		if err != nil {
			t.Fatalf("catalog statement with %d subscriptions: %v", n, err)
		}
		got, err := scanSubscriptionRows(rows)
		if n > 200 {
			if got != nil || err == nil || !strings.Contains(err.Error(), "200") {
				t.Errorf("catalog %d returned %d items and %v, want unavailable at cap 200",
					n, len(got), err)
			}
			continue
		}
		if err != nil || len(got) != n || got[0].Name != "demo_1" {
			t.Fatalf("catalog %d returned %d items and %v, want full reading", n, len(got), err)
		}
	}
}

func TestSignalPG19SubscriptionIdentityProjection(t *testing.T) {
	pool := testPool(t)
	rows, err := pool.Query(context.Background(), pg19SubscriptionRows+subscriptionsSQL(190000))
	if err != nil {
		t.Fatal(err)
	}
	got, err := scanSubscriptionRows(rows)
	if err != nil || len(got) != 2 {
		t.Fatalf("projected rows %v, %v", got, err)
	}
	for i, sub := range got {
		data, err := json.Marshal(sub)
		if err != nil {
			t.Fatal(err)
		}
		var row struct {
			OID uint32 `json:"oid"`
		}
		if err := json.Unmarshal(data, &row); err != nil || row.OID != uint32(i+1) {
			t.Errorf("%s OID = %d, %v, want %d", sub.Name, row.OID, err, i+1)
		}
	}
}
