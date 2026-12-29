package collector

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// These statement-local rows exercise ambiguous worker selection and scan shape
// under real PostgreSQL. The analyzer suite also runs live publisher/subscriber tests.
// No concurrent access test here: the query and scanner share no mutable state.
const pg19SubscriptionRows = `
WITH pg_subscription(oid, subname, subenabled, subdbid) AS (
    SELECT id, label, true, d.oid
    FROM pg_catalog.pg_database d
    CROSS JOIN (VALUES (1, 'mixed'), (2, 'sequence_only')) names(id, label)
    WHERE d.datname = current_database()
    UNION ALL SELECT 3, 'other_database', true, 0::oid
), pg_stat_subscription AS (
    SELECT w.*, NULL::pg_lsn AS received_lsn, NULL::pg_lsn AS latest_end_lsn,
           NULL::timestamptz AS latest_end_time, NULL::timestamptz AS last_msg_receipt_time
    FROM (VALUES
        (1, 'sequence synchronization', 11, NULL::int, NULL::oid),
        (1, 'parallel apply', 12, 21, NULL),
        (1, 'table synchronization', 13, NULL, 7001::oid),
        (1, 'apply', 21, NULL, NULL),
        (2, 'sequence synchronization', 22, NULL, NULL)
    ) AS w(subid, worker_type, pid, leader_pid, relid)
), pg_stat_subscription_stats AS (
    SELECT 1 AS subid, 3::bigint AS apply_error_count, 5::bigint AS sync_seq_error_count,
           7::bigint AS sync_table_error_count, 2::bigint AS confl_insert_exists,
           '2026-12-12 00:00:00+00'::timestamptz AS stats_reset
)
`

func TestPG19SubscriptionProjection(t *testing.T) {
	query := subscriptionsSQL(190000)
	for _, forbidden := range []string{credentialsColumn, "to_jsonb(sub)", "sub.*"} {
		if strings.Contains(query, forbidden) {
			t.Fatalf("subscription query exposes a restricted field through %q", forbidden)
		}
	}
	pool := testPool(t)
	rows, err := pool.Query(context.Background(), pg19SubscriptionRows+query)
	if err != nil {
		t.Fatalf("PG19 subscription columns: %v", err)
	}
	got, err := scanSubscriptionRows(rows)
	if err != nil || len(got) != 2 {
		t.Fatalf("subscription rows = %+v, %v, want only the two local subscriptions", got, err)
	}
	sub := got[0]
	if sub.Name != "mixed" || sub.WorkerPID == nil || *sub.WorkerPID != 21 {
		t.Errorf("wanted the leader apply worker, got %+v", sub)
	}
	if sub.Conflicts["confl_insert_exists"] != 2 || len(sub.Conflicts) != 1 {
		t.Errorf("conflict detail = %v, want just the insert conflict counter", sub.Conflicts)
	}
	counters := pg19CounterJSON(t, sub)
	if counters["sync_seq_error_count"] != "5" || counters["sync_table_error_count"] != "7" ||
		counters["apply_error_count"] != "3" {
		t.Errorf("lost distinct PostgreSQL 19 error counters: %v", counters)
	}
	other := got[1]
	if other.Name != "sequence_only" || other.WorkerPID != nil {
		t.Errorf("a sequence synchronization worker cannot stand in for apply: %+v", other)
	}
	if c := pg19CounterJSON(t, other); len(c) != 0 {
		t.Errorf("missing statistics appeared as measured counters: %v", c)
	}
}

func pg19CounterJSON(t *testing.T, s SubscriptionInfo) map[string]string {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for k, v := range fields {
		if strings.HasSuffix(k, "_error_count") {
			got[k] = string(v)
		}
	}
	return got
}
