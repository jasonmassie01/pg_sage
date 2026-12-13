package agentguard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// The kill's record of the backends it signalled (backendSet) and how
// terminate uses it, without a database; kill_exiting_db_test.go runs them
// against a backend held in its exit.
//
// No concurrent access tests: a backendSet belongs to one server of one
// kill and is used by one goroutine at a time.

func TestBackendSet_AddCountsEachBackendOnce(t *testing.T) {
	start := time.Date(2026, 12, 11, 19, 8, 45, 569440000, time.UTC)
	s := backendSet{}
	require.True(t, s.add(backendKey{pid: 41, start: start}))
	require.False(t, s.add(backendKey{pid: 41, start: start}), "the same backend again")
	require.True(t, s.add(backendKey{pid: 41, start: start.Add(time.Microsecond)}),
		"a reused pid with a later start is another backend")
	require.True(t, s.add(backendKey{pid: 41}), "a hidden start is a key of its own")
	require.False(t, s.add(backendKey{pid: 41}), "matched by pid alone")
	require.Len(t, s, 3)
}

func TestBackendSet_KnownSkipsOnlyReadStarts(t *testing.T) {
	pids, starts := backendSet{}.known()
	require.NotNil(t, pids, "empty arrays, not NULL, for terminateSQL")
	require.NotNil(t, starts)
	require.Empty(t, pids)
	require.Empty(t, starts)
	a := time.Date(2026, 12, 11, 19, 0, 0, 1000, time.UTC)
	b := a.Add(time.Second)
	s := backendSet{{pid: 7, start: a}: true, {pid: 8}: true, {pid: 9, start: b}: true}
	pids, starts = s.known()
	require.Len(t, pids, 2)
	require.Len(t, starts, 2)
	got := map[int]time.Time{}
	for i := range pids {
		got[pids[i]] = starts[i]
	}
	require.Equal(t, map[int]time.Time{7: a, 9: b}, got,
		"pairs stay aligned; pid 8, whose start is hidden, is not skipped")
}

// fakeSignal is a rowQuery whose Query returns rows, or fails with err; it
// keeps the arguments it was given.
type fakeSignal struct {
	rows pgx.Rows
	err  error
	args []any
}

func (f *fakeSignal) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	f.args = args
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

func (f *fakeSignal) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

// fakeEnded is one backend terminateSQL signalled.
type fakeEnded struct {
	pid   int
	start *time.Time // nil: the signalling role may not read it
	role  string
}

// endedRows is a pgx.Rows over what terminateSQL returned.
type endedRows struct {
	rows []fakeEnded
	at   int
}

func (r *endedRows) Close()                                       {}
func (r *endedRows) Err() error                                   { return nil }
func (r *endedRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *endedRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *endedRows) RawValues() [][]byte                          { return nil }
func (r *endedRows) Conn() *pgx.Conn                              { return nil }

func (r *endedRows) Next() bool {
	r.at++
	return r.at <= len(r.rows)
}

func (r *endedRows) Scan(dest ...any) error {
	x := r.rows[r.at-1]
	*dest[0].(*int), *dest[1].(**time.Time), *dest[2].(*string) = x.pid, x.start, x.role
	return nil
}

func (r *endedRows) Values() ([]any, error) {
	x := r.rows[r.at-1]
	return []any{x.pid, x.start, x.role}, nil
}

// Pass by pass, as checkPrimary and a replica's check run them: terminate
// counts a backend the first time it records it, and the report names the
// role of every lookalike session a pass ended. With backend_start hidden
// the kill cannot tell a new backend that reuses a recorded pid from the
// one it ended: terminateSQL skips neither, so the new one is ended and
// named but not counted.
func TestTerminate_CountsOnceNamesEveryLookalike(t *testing.T) {
	agent, look, other := BrokerRoleName(validPID), "sage_agent_lookalike", "sage_agentb_x"
	start := time.Date(2026, 12, 11, 19, 0, 0, 0, time.UTC)
	later := start.Add(time.Second)
	r := &clusterRun{dbs: make([]DatabaseReport, 1), signalled: backendSet{}}
	for i, pass := range []struct {
		why        string
		ended      []fakeEnded
		n          int // this pass's count
		terminated int // the report's, after the pass
		lookalikes []string
	}{
		{"first pass", []fakeEnded{{7, &start, agent}, {8, nil, look}}, 2, 2, []string{look}},
		{"pid 8 again, still exiting", []fakeEnded{{8, nil, look}}, 0, 2, []string{look}},
		{"a new backend on pid 8", []fakeEnded{{8, nil, other}}, 0, 2, []string{look, other}},
		{"a new backend on pid 7", []fakeEnded{{7, &later, agent}}, 1, 3, []string{look, other}},
	} {
		q := &fakeSignal{rows: &endedRows{rows: pass.ended}}
		e, err := terminate(context.Background(), q, killScope{all: true}, "", r.signalled)
		require.NoError(t, err, "pass %d: %s", i, pass.why)
		require.Equal(t, pass.n, e.n, "pass %d: %s", i, pass.why)
		r.noteEnded(e)
		require.Equal(t, pass.terminated, r.dbs[0].BackendsTerminated, "pass %d: %s", i, pass.why)
		require.Equal(t, pass.lookalikes, r.dbs[0].Lookalikes, "pass %d: %s", i, pass.why)
	}
	require.Len(t, r.signalled, 3, "7 and 8, and 7's new backend")
}

// terminate passes the backends already ended for terminateSQL to skip; a
// failed pass reaches the caller (naming the grant when the signal was
// refused) and records nothing, so the next pass tries those backends again.
func TestTerminate_FailedPassRecordsNothing(t *testing.T) {
	start := time.Date(2026, 12, 11, 19, 0, 0, 0, time.UTC)
	k := killScope{scope: KillScopePrincipal, ids: []string{validPID}}
	for name, tc := range map[string]struct {
		err  error
		want string
		hint bool
	}{
		"refused": {&pgconn.PgError{Code: "42501", Message: "permission denied"},
			"GRANT pg_signal_backend", true},
		"connection lost": {errors.New("conn closed"), "terminating agent backends: conn closed",
			false},
	} {
		signalled := backendSet{{pid: 7, start: start}: true, {pid: 8}: true}
		q := &fakeSignal{err: tc.err}
		e, err := terminate(context.Background(), q, k, "orders", signalled)
		require.ErrorIs(t, err, tc.err, name)
		require.ErrorContains(t, err, tc.want, name)
		require.Equal(t, tc.hint, strings.Contains(err.Error(), "pg_signal_backend"), name)
		require.Zero(t, e.n, name)
		require.Empty(t, e.lookalikes, name)
		require.Len(t, signalled, 2, name+": a failed pass records no backend")
		require.Len(t, q.args, 5, name)
		require.Equal(t, []string{BrokerRoleName(validPID), LoginRoleName(validPID)},
			q.args[0], name)
		require.Equal(t, false, q.args[1], name)
		require.Equal(t, "orders", q.args[2], name)
		require.Equal(t, []int{7}, q.args[3], name)
		require.Equal(t, []time.Time{start}, q.args[4], name)
	}
}
