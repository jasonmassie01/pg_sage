package agentguard

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// The kill's record of the backends it signalled on one server
// (backendSet) against a live server, with one agent backend held in its
// exit (kill_exiting_db_test.go): terminateSQL skips a recorded backend by
// pid and backend_start, so a pass neither signals nor counts it again,
// while a new backend that reuses a recorded pid is still ended.
//
// No concurrent access tests: a backendSet belongs to one server of one
// kill and is used by one goroutine at a time.

// signalledBy runs terminateSQL as the next pass would and returns the
// pids it signalled.
func signalledBy(t *testing.T, q rowQuery, k killScope, signalled backendSet) []int {
	t.Helper()
	pids, starts := signalled.known()
	rows, err := q.Query(context.Background(), terminateSQL, k.roles(), k.anyRole(), "",
		pids, starts)
	require.NoError(t, err)
	got, err := pgx.CollectRows(rows, scanEnded)
	require.NoError(t, err)
	out := []int{}
	for _, g := range got {
		out = append(out, g.key.pid)
	}
	return out
}

// terminateSQL skips a backend this kill signalled when the signalling
// role reads its backend_start, so it is signalled once. When the start is
// hidden it is signalled again (harmless while it exits: a pid alone could
// be a new backend's), and terminate still counts it once.
func TestKill_TerminateSkipsWhatItSignalled(t *testing.T) {
	for _, id := range signalIdentities {
		t.Run(id.name, func(t *testing.T) {
			f, p, _, held := exitCase(t, id.signal)
			ctx := context.Background()
			pool := f.targets[0].signalPool()
			k := killScope{scope: KillScopePrincipal, ids: []string{p.ID}}
			signalled := backendSet{}
			first, err := terminate(ctx, pool, k, "", signalled)
			require.NoError(t, err)
			require.Equal(t, 1, first.n)
			require.Len(t, signalled, 1)
			want := []int{}
			if id.hidden {
				want = []int{held.pid}
			}
			require.Equal(t, want, signalledBy(t, pool, k, signalled))
			again, err := terminate(ctx, pool, k, "", signalled)
			require.NoError(t, err)
			require.Zero(t, again.n, "the held backend is not counted again")
			require.Len(t, signalled, 1)
			require.Equal(t, 1, countBackends(t, f.super, p.BrokerRole()), "still exiting")
		})
	}
}

// A pid is reused once its process exits. A backend that raced the kill
// may get the pid of one the kill already ended: the record holds that pid
// with the earlier backend's backend_start. terminateSQL must not skip the
// new backend, so it is ended and counted. Matched by pid alone it would
// keep running, every pass would find it, and the database would stay
// unverified until the timeout. The held backend stands for the new one.
func TestKill_TerminateEndsAReusedPid(t *testing.T) {
	for _, id := range signalIdentities {
		t.Run(id.name, func(t *testing.T) {
			f, p, _, held := exitCase(t, id.signal)
			ctx := context.Background()
			k := killScope{scope: KillScopePrincipal, ids: []string{p.ID}}
			earlier := backendKey{pid: held.pid,
				start: time.Date(2001, 2, 3, 4, 5, 6, 7000, time.UTC)}
			signalled := backendSet{earlier: true}
			e, err := terminate(ctx, f.targets[0].signalPool(), k, "", signalled)
			require.NoError(t, err)
			require.Equal(t, 1, e.n, "the backend that holds the pid now is counted")
			require.Len(t, signalled, 2, "and recorded beside the earlier one")
			for b := range signalled {
				require.Equal(t, held.pid, b.pid)
				if b != earlier {
					require.Equal(t, id.hidden, b.start.IsZero(),
						"recorded with its own backend_start when the role reads it")
				}
			}
			// It was signalled: once its exit may take the lock, it leaves.
			held.unlock(t)
			require.NoError(t, waitGone(ctx, f.super, "pid = $1", held.pid),
				"the backend that holds the pid now is ended")
		})
	}
}
