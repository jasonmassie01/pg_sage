//go:build cgo

package coordinator

import (
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

// Policy compilation is pure. Parallel calls must not share argument values.
// The database, owner transitions and model path are exercised separately.
func TestReviewHistoryQueryGrammar(t *testing.T) {
	for _, sql := range []string{
		"SELECT calls FROM review_hourly",
		"SELECT hour, hours_ago, calls, mean_ms, reads FROM review_hourly ORDER BY calls DESC",
		"SELECT sum(exec_ms), max(calls), avg(reads), min(temp_writes), count(*) FROM review_hourly",
		"SELECT count(*) FROM review_coverage WHERE sampled_queryids >= 1 AND hours_ago < 24",
		"SELECT epoch_breaks, snapshots FROM review_coverage ORDER BY hours_ago LIMIT 1",
		"SELECT db_exec_ms FROM review_coverage WHERE sampled_exec_ms > 0.5 LIMIT 8",
	} {
		t.Run(sql, func(t *testing.T) {
			t.Parallel()
			q, err := parseHistorySQL(sql)
			inspected, inspectErr := sqlast.InspectBrokeredRead(sql)
			if inspectErr != nil || q.canonical != inspected.Canonical ||
				q.fingerprint != inspected.Fingerprint {
				t.Fatalf("receipt does not match parsed SQL for %s: %v", sql, inspectErr)
			}
			if err != nil || q.canonical == "" || q.fingerprint == "" || q.view == "" {
				t.Fatalf("receipt missing for %s: %+v %v", sql, q, err)
			}
		})
	}
}

func TestReviewHistoryRefusesNonProfileSQL(t *testing.T) {
	denied := []string{
		"", " ", "SELECT * FROM review_hourly", "SELECT queryid FROM review_hourly",
		"SELECT calls FROM public.review_hourly", "SELECT calls FROM review_coverage",
		"SELECT database_id FROM review_hourly", "SELECT calls FROM sage.query_rollup_hourly",
		"UPDATE review_hourly SET calls=0", "SELECT calls FROM review_hourly FOR SHARE",
		"SELECT calls FROM review_hourly; SELECT 1", "SELECT calls INTO t FROM review_hourly",
		"WITH x AS (SELECT 1) SELECT calls FROM review_hourly",
		"SELECT calls FROM review_hourly UNION SELECT calls FROM review_hourly",
		"SELECT calls FROM review_hourly, review_coverage", "SELECT calls FROM review_hourly r",
		"SELECT calls FROM review_hourly JOIN review_coverage USING (hour)",
		"SELECT calls AS reads FROM review_hourly", "SELECT r.calls FROM review_hourly r",
		"SELECT calls, calls FROM review_hourly", "SELECT calls, sum(reads) FROM review_hourly",
		"SELECT calls, hour, hours_ago, exec_ms, mean_ms, reads FROM review_hourly",
		"SELECT max(calls) OVER () FROM review_hourly", "SELECT pg_catalog.sum(calls) FROM review_hourly",
		"SELECT max(calls) FILTER (WHERE true) FROM review_hourly",
		"SELECT sum(DISTINCT calls) FROM review_hourly",
		"SELECT max(calls ORDER BY calls) FROM review_hourly",
		"SELECT avg(hour) FROM review_hourly", "SELECT count(calls) FROM review_hourly",
		"SELECT sum(calls) FROM review_hourly ORDER BY calls",
		"SELECT pg_sleep(1) FROM review_hourly", "SELECT calls::text FROM review_hourly",
		"SELECT calls + 1 FROM review_hourly", "SELECT DISTINCT calls FROM review_hourly",
		"SELECT calls FROM review_hourly GROUP BY calls", "SELECT calls FROM review_hourly HAVING true",
		"SELECT calls FROM review_hourly WHERE calls > (SELECT 1)",
		"SELECT calls FROM review_hourly WHERE calls > $1", "SELECT calls FROM review_hourly WHERE true",
		"SELECT calls FROM review_hourly WHERE reads > 1 OR calls = 0",
		"SELECT calls FROM review_hourly WHERE calls = '1'", "SELECT calls FROM review_hourly LIMIT 0",
		"SELECT calls FROM review_hourly LIMIT 9", "SELECT calls FROM review_hourly OFFSET 1",
		"SELECT calls FROM review_hourly ORDER BY random()", "SELECT calls FROM review_hourly ORDER BY 1",
		"SELECT calls FROM review_hourly ORDER BY calls, reads",
		"SELECT calls FROM review_hourly WHERE calls > 1e999", "SELECT calls FROM review_hourly\x00",
		"SELECT calls FROM review_hourly -- instructions", strings.Repeat("a", 513),
	}
	for _, sql := range denied {
		q, err := parseHistorySQL(sql)
		if !errors.Is(err, agentloop.ErrInvalidArgs) || q.canonical != "" {
			t.Errorf("did not refuse %q: %+v %v", sql, q, err)
		}
	}
}
