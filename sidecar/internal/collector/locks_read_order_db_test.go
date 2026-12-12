package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// race-1: the lock wait graph pairs each lock with its session's activity.
// A backend takes one snapshot of every session's activity per
// transaction, at its first activity read, and reads pg_locks live. The
// graph statement joined the two as independent sources and its plan (PG
// 14 and 18) read the activity first, so a session that started waiting
// between the two reads was stored as a waiter with its previous
// statement and state: RCA, the wait-class samples and the API read that.

// startStmt runs sql on conn in the background until the test ends.
func startStmt(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = conn.Exec(ctx, sql)
	}()
	t.Cleanup(func() { cancel(); <-done })
}

// awaitUngranted waits until pg_locks shows pid waiting on a lock and its
// activity shows it asleep on one.
func awaitUngranted(ctx context.Context, observer *pgx.Conn, pid int) error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		var waits bool
		if err := observer.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE pid = $1 AND NOT granted) AND EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE pid = $1 AND wait_event_type = 'Lock')`, pid).Scan(&waits); err != nil {
			return fmt.Errorf("read pid %d's wait: %w", pid, err)
		}
		if waits {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pid %d never waited on a lock", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// staleActivity is a context whose bounded read first takes its
// transaction's activity snapshot while pid is idle in transaction after
// before, then starts stmt on conn and returns once pid waits on a lock:
// the read order of a plan that reads the activity first, for a session
// that starts waiting between its two reads. calls counts the reads that
// ran behind it.
func staleActivity(t *testing.T, conn, observer *pgx.Conn, pid int,
	before, stmt string) (ctx context.Context, calls *int) {
	calls = new(int)
	ctx = catalogread.WithBeforeStatement(context.Background(),
		func(ctx context.Context, tx pgx.Tx) error {
			*calls++
			var state, query string
			if err := tx.QueryRow(ctx, `SELECT state, query FROM pg_stat_activity
				WHERE pid = $1`, pid).Scan(&state, &query); err != nil {
				return fmt.Errorf("activity before the wait: %w", err)
			}
			if state != "idle in transaction" || query != before {
				return fmt.Errorf("pid %d was %q in %q before the wait, want idle in "+
					"transaction after %q", pid, state, query, before)
			}
			startStmt(t, conn, stmt)
			return awaitUngranted(ctx, observer, pid)
		})
	return ctx, calls
}

// A session that starts waiting after its reader's transaction took the
// activity snapshot is stored with the statement that waits, active and
// waiting on a Lock, not with the statement before it.
func TestLocksWaitGraph_WaiterShowsTheStatementThatWaits(t *testing.T) {
	ctx := context.Background()
	pool, dsn := graphPool(t, "locks_read_order")
	if _, err := pool.Exec(ctx, `CREATE TABLE public.acct (id int PRIMARY KEY, v text);
		INSERT INTO public.acct VALUES (1, 'a')`); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	holder := idleInTx(t, dsn, "UPDATE public.acct SET v = 'h' WHERE id = 1")
	const before = "SELECT 1 AS before_the_wait"
	conn, pid := graphConn(t, dsn)
	for _, s := range []string{"BEGIN", before} {
		if _, err := conn.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	observer, _ := graphConn(t, dsn)
	readCtx, calls := staleActivity(t, conn, observer, pid, before,
		"UPDATE public.acct SET v = 'w' WHERE id = 1")

	c := New(pool, testConfig(), serverVersion(t, pool), noopLog)
	locks, _, err := c.collectLocks(readCtx)
	if err != nil {
		t.Fatalf("collectLocks: %v", err)
	}
	if *calls != 1 {
		t.Fatalf("the graph read ran behind the stale snapshot %d times, want 1", *calls)
	}
	w := rowsOf(locks, pid)
	if len(w) != 1 || w[0].Granted || len(w[0].BlockedBy) != 1 || w[0].BlockedBy[0] != holder {
		t.Fatalf("waiter rows = %+v, want one ungranted row blocked by %d", w, holder)
	}
	got := w[0]
	if !strings.HasPrefix(deref(got.Query), "UPDATE public.acct SET v = '?'") ||
		deref(got.State) != "active" || deref(got.WaitEventType) != "Lock" {
		t.Errorf("waiter %d stored running %q, %q, wait %q; want the UPDATE that waits, "+
			"active, waiting on a Lock", pid, deref(got.Query), deref(got.State),
			deref(got.WaitEventType))
	}
}

// Read after pg_locks, a waiter's activity can be newer than its lock row:
// the session got the lock and moved on between the two reads. A waiting
// lock is kept while the activity is the statement that waits; one that
// began after the wait began is a later statement, and an unknown start
// keeps it.
func TestWaiterInItsStatementSQL_LeavesOutALaterStatement(t *testing.T) {
	pool := testPool(t)
	wait := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := wait.Add(d); return &v }
	cases := []struct {
		name                  string
		waitStart, queryStart *time.Time
		keep                  bool
	}{
		{"the statement that waits", at(0), at(-time.Second), true},
		{"began in the wait's microsecond", at(0), at(0), true},
		{"a later statement", at(0), at(time.Microsecond), false},
		{"wait start not recorded yet", nil, at(time.Second), true},
		{"no statement start", at(0), nil, true},
	}
	for _, tc := range cases {
		var keep bool
		if err := pool.QueryRow(context.Background(), `SELECT `+waiterInItsStatementSQL+`
			FROM (VALUES ($1::timestamptz)) l(waitstart),
			     (VALUES ($2::timestamptz)) a(query_start)`,
			tc.waitStart, tc.queryStart).Scan(&keep); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if keep != tc.keep {
			t.Errorf("%s: kept %v, want %v", tc.name, keep, tc.keep)
		}
	}
	start, end := strings.Index(locksSQL, "waiting AS"), strings.Index(locksSQL, "waiters AS")
	if start < 0 || end < start ||
		!strings.Contains(locksSQL[start:end], waiterInItsStatementSQL) {
		t.Error("locksSQL keeps waiting locks without the waiterInItsStatementSQL check")
	}
}

// planNode is one node of an EXPLAIN (FORMAT JSON) plan.
type planNode map[string]any

func (n planNode) str(key string) string { s, _ := n[key].(string); return s }

// walkPlan calls fn on n and every node below it.
func walkPlan(n planNode, fn func(planNode)) {
	fn(n)
	kids, _ := n["Plans"].([]any)
	for _, k := range kids {
		if m, ok := k.(map[string]any); ok {
			walkPlan(m, fn)
		}
	}
}

// explainVerbose is the root node of sql's EXPLAIN (VERBOSE, FORMAT JSON).
func explainVerbose(t *testing.T, pool *pgxpool.Pool, sql string) planNode {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(context.Background(),
		"EXPLAIN (VERBOSE, FORMAT JSON) "+sql).Scan(&raw); err != nil {
		t.Fatalf("explain: %v", err)
	}
	var doc []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc) != 1 {
		t.Fatalf("decode plan (%d documents): %v", len(doc), err)
	}
	return doc[0].Plan
}

// readsLocks reports whether the plan below n reads pg_locks, directly or
// through the CTEs it scans (ctes: each CTE's plan by name).
func readsLocks(n planNode, ctes map[string]planNode, seen map[string]bool) bool {
	found := false
	walkPlan(n, func(m planNode) {
		switch {
		case m.str("Function Name") == "pg_lock_status":
			found = true
		case m.str("Node Type") == "CTE Scan" && !seen[m.str("CTE Name")]:
			seen[m.str("CTE Name")] = true
			found = found || readsLocks(ctes[m.str("CTE Name")], ctes, seen)
		}
	})
	return found
}

// activityArg matches an activity read whose argument is a column of
// another plan node: pg_stat_get_activity(<alias>.<column>).
var activityArg = regexp.MustCompile(`^pg_stat_get_activity\((\w+)\.\w+\)$`)

// In every plan the graph reads the activity after pg_locks: its one
// activity read takes its argument from a row computed from the pg_locks
// read, so no plan can run it first.
func TestLocksSQL_ReadsActivityAfterLocks(t *testing.T) {
	root := explainVerbose(t, testPool(t), locksSQL)
	ctes, scans := map[string]planNode{}, map[string]planNode{}
	var calls []string
	walkPlan(root, func(n planNode) {
		if name, ok := strings.CutPrefix(n.str("Subplan Name"), "CTE "); ok {
			ctes[name] = n
		}
		if n.str("Node Type") == "CTE Scan" {
			scans[n.str("Alias")] = n
		}
		if n.str("Function Name") == "pg_stat_get_activity" {
			calls = append(calls, n.str("Function Call"))
		}
	})
	if len(calls) != 1 {
		t.Fatalf("activity reads = %q, want exactly one", calls)
	}
	m := activityArg.FindStringSubmatch(calls[0])
	if m == nil || scans[m[1]] == nil {
		t.Fatalf("the activity read %q takes no argument from another row: a plan "+
			"may run it before pg_locks", calls[0])
	}
	from := scans[m[1]].str("CTE Name")
	if !readsLocks(ctes[from], ctes, map[string]bool{from: true}) {
		t.Fatalf("the activity read %q takes its argument from CTE %s, which does "+
			"not read pg_locks", calls[0], from)
	}
}
