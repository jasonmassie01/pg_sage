package collector

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/selfmonitor"
)

// Exercise the actual waiting CTE, blocker lookup, ordering and cap. Statement-local
// rows stand in for waiters whose blocker has no visible backend. The five oldest
// sessions are all in the first 200. No real backend uses these synthetic PIDs.
const signalWaitingRows = `WITH d AS (SELECT 0::oid AS oid),
lk AS MATERIALIZED (
    SELECT 'transactionid'::text AS locktype, 'ShareLock'::text AS mode,
           false AS granted, NULL::oid AS relation, NULL::oid AS database,
           2147400000+i AS pid, now() AS waitstart
    FROM generate_series(1,$1::int) n(i)
), act AS MATERIALIZED (
    SELECT pid, 'SELECT 1'::text AS query,'active'::text AS state,
           'Lock'::text AS wait_event_type,'transactionid'::text AS wait_event,
           now() AS backend_start,now() AS query_start,now() AS xact_start,
           now() AS state_change,NULL::bigint AS query_id,true AS client,
           1::bigint AS xmin_age
    FROM lk
),`

func TestSignalLifecycleInvisibleBlockerOverflow(t *testing.T) {
	pool := testPool(t)
	_, tail, ok := strings.Cut(locksSQL, selfmonitor.ActivityExclusionSQL("a")+"),")
	if !ok {
		t.Fatal("missing activity boundary in lock graph query")
	}
	for _, n := range []int{199, 200, 201, 403} {
		rows, err := pool.Query(context.Background(), signalWaitingRows+tail, n)
		if err != nil {
			t.Fatalf("wait graph: %v", err)
		}
		locks, err := scanLocks(rows)
		if err != nil {
			t.Fatalf("scan at %d: %v", n, err)
		}
		kept, dropped := capLocks(locks)
		if len(kept) != min(n, 200) || dropped != min(max(n-200, 0), 1) {
			t.Errorf("%d candidates: kept %d dropped %d", n, len(kept), dropped)
		}
		for i, l := range kept {
			if l.PID != 2147400001+i || l.Granted || len(l.BlockedBy) > 0 {
				t.Fatalf("unexpected graph entry at %d: %+v", i, l)
			}
		}
	}
}
