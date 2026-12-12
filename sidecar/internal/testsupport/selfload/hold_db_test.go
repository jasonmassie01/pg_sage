package selfload

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestQueueOnWaitsBehindTheHolderAndHoldShareIsGranted(t *testing.T) {
	w := New(t, liveDSN(t))
	w.StartApp(t)
	waiter := w.QueueOn(t, w.AppTable, true)
	holder := w.HoldShare(t, w.SageTable, false)
	if app, s, wait := sessionState(t, w, waiter); app != "pg_sage" || s != "active" ||
		!strings.HasPrefix(wait, "Lock/") {
		t.Errorf("queued session %d: %q %q %q, want pg_sage active waiting on a lock",
			waiter, app, s, wait)
	}
	var granted bool
	if err := w.admin.QueryRow(context.Background(), `SELECT EXISTS (
		SELECT 1 FROM pg_locks WHERE pid = $1 AND relation = $2::regclass
		   AND mode = 'AccessShareLock' AND granted)`, holder, w.SageTable).
		Scan(&granted); err != nil {
		t.Fatal(err)
	}
	if app, s, _ := sessionState(t, w, holder); app != AppName ||
		s != "idle in transaction" || !granted {
		t.Fatalf("holding session %d: %q %q granted=%v, want %q idle in transaction "+
			"holding ACCESS SHARE on %s", holder, app, s, granted, AppName, w.SageTable)
	}
}

func TestAfterActivityReadChecksWhatTheSnapshotMissed(t *testing.T) {
	w := New(t, liveDSN(t))
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, w.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	read := func(before []int, start func() []int) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		return AfterActivityRead(ctx, tx, before, start)
	}
	app := w.HoldShare(t, w.AppTable, false)
	sage := func() []int { return []int{w.HoldShare(t, w.AppTable, true)} }
	if err := read([]int{app}, sage); err != nil {
		t.Fatalf("a session that locked after the read: %v", err)
	}
	unlocked := func() []int {
		c := connect(t, w.DSN, AppName, false)
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		pid := pidOf(t, c)
		w.pids = append(w.pids, pid)
		return []int{pid}
	}
	for _, tc := range []struct {
		name   string
		before []int
		start  func() []int
		want   string
	}{
		{"started before, listed after", nil, func() []int { return []int{app} },
			fmt.Sprintf("1 of the sessions started after the activity read ([%d]) are in "+
				"it, want none", app)},
		{"listed before, not in the snapshot", []int{app, -1}, sage,
			fmt.Sprintf("1 of the sessions started before the activity read ([%d -1]) are "+
				"in it, want all", app)},
		{"started after without a lock", nil, unlocked, "hold or wait for a lock, want all"},
		{"none started", nil, func() []int { return nil }, "no session started"},
	} {
		if err := read(tc.before, tc.start); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one containing %q", tc.name, err, tc.want)
		}
	}
}
