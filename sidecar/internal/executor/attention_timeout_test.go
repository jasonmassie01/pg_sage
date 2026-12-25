package executor

import (
	"sync"
	"testing"
	"time"
)

// The Inbox must use the same grace as the executor. It reads only policy
// and the statement class, without a pool or a decision.
func TestAttentionApplyTimeoutFor(t *testing.T) {
	e := classTimeoutExecutor(7200, 3600, 1800, 300)
	var missing *Executor
	cases := []struct {
		e    *Executor
		sql  string
		want int
	}{
		{e, "", 360},
		{e, "VACUUM FULL public.jobs", 360},
		{e, "ALTER TABLE public.jobs SET (fillfactor=70)", 360},
		{e, "CREATE INDEX CONCURRENTLY j ON public.jobs (id)", 7260},
		{e, "REINDEX INDEX CONCURRENTLY public.jobs_ix", 3660},
		{e, "VACUUM public.jobs", 1860},
		{e, "INVALID 'VACUUM'", 360},
		{missing, "", 360},
		{missing, "VACUUM public.jobs", 14460},
	}
	var wg sync.WaitGroup
	for i, tc := range cases {
		wg.Go(func() {
			got := tc.e.ApplyTimeoutFor(tc.sql)
			if got != time.Duration(tc.want)*time.Second {
				t.Errorf("case %d got %s, want %ds", i, got, tc.want)
			}
		})
	}
	wg.Wait()
}
