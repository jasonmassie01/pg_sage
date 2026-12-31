package collector

import (
	"testing"
)

// The query needs the observation time even when reading a row takes
// longer than receiving a message. Force the delay before the first row
// without relying on a replication worker to hit a microsecond window.
// The live subscription history test covers the concurrent writer. The
// existing inventory checks cover the empty marker and failed reads.
func TestSubscriptionObservationTime(t *testing.T) {
	p := testPool(t)
	v := serverVersion(t, p)
	for _, query := range []string{subscriptionsSQL(v), subscriptionCatalogSQL(v)} {
		// OFFSET is evaluated before requesting a row from the underlying plan.
		const after = `
 OFFSET (SELECT 0 FROM pg_sleep(0.025))
)
SELECT extract(epoch FROM read_at - statement_timestamp())::float8,
       read_at <= clock_timestamp()
FROM observed`
		var elapsed float64
		var reached bool
		sql := "WITH observed AS MATERIALIZED (" + query + after
		if err := p.QueryRow(t.Context(), sql).Scan(&elapsed, &reached); err != nil {
			t.Fatalf("measure the subscription observation delay on %d: %v", v, err)
		}
		if elapsed < 0.020 || !reached {
			t.Errorf("read time offset %.6fs, reached %t, expected after the delay and by now",
				elapsed, reached)
		}
	}
}
