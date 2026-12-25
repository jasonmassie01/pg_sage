package agentguard

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// The first control write has to time out. Only canceling the registered
// statement releases the share lock, allowing the retry to freeze the row.
// A kill must revoke the token on that path. An operator freeze keeps it.
func TestManualRoleBlockedApplyRetryRevokesToken(t *testing.T) {
	for _, operation := range []string{"freeze", "kill"} {
		t.Run(operation, func(t *testing.T) {
			f, p := manualGuard(t)
			ctx := t.Context()
			token := f.agentToken(t, p).ID
			f.cfg.LockTimeout = 250 * time.Millisecond
			f.targets[0].DatabaseID = "00000000-0000-4000-8000-00000000c113"
			f.rebuild(t)
			done := startManualApply(t, f, p)
			var rep KillReport
			var err error
			var want int64
			if operation == "kill" {
				rep, err = f.sw.Kill(ctx, killPrincipal(p))
				want = 1
			} else {
				rep, err = f.sw.Freeze(ctx, FreezeRequest{
					PrincipalID: p.ID, Reason: "pause during apply", Actor: "operator"})
			}
			require.NoError(t, err)
			var pg *pgconn.PgError
			select {
			case statementErr := <-done:
				require.True(t, errors.As(statementErr, &pg), "statement: %v", statementErr)
				require.Equal(t, "57014", pg.Code)
			case <-time.After(5 * time.Second):
				t.Fatal("registered apply did not return after cancellation")
			}
			require.Len(t, rep.Databases, 1)
			require.Equal(t, 1, rep.Databases[0].StatementsCancelled)
			require.True(t, rep.Verified)
			require.Empty(t, rep.ControlError)
			require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
			require.Equal(t, []string{p.ID}, rep.Principals)
			require.Equal(t, want == 1, f.tokenRevoked(t, token),
				"token state after successful retry, report revoked %d", rep.TokensRevoked)
			require.Equal(t, want, rep.TokensRevoked)
		})
	}
}

// Run the control hold and the target statement in one local transaction.
// The administrator can cancel its own transaction on every supported major.
func startManualApply(t *testing.T, f *killFixture, p Principal) <-chan error {
	t.Helper()
	ctx := t.Context()
	db := f.targets[0].DatabaseID
	tx, err := f.admin.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("release apply transaction: %v", err)
		}
	})
	var one int
	require.NoError(t, tx.QueryRow(ctx, holdSQL, p.ID).Scan(&one))
	require.Equal(t, 1, one)
	pid := int(tx.Conn().PgConn().PID())
	require.NoError(t, RegisterInflight(ctx, f.super, p.ID, db, pid, 0))
	t.Cleanup(func() {
		require.NoError(t, UnregisterInflight(context.Background(), f.super, db, pid))
	})
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_, err := tx.Exec(ctx, "SELECT pg_sleep(30)")
		done <- err
	}()
	t.Cleanup(func() { <-exited })
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var sleeping bool
		err := f.super.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE pid = $1 AND wait_event = 'PgSleep')`, pid).Scan(&sleeping)
		require.NoError(t, err)
		if sleeping {
			return done
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the registered transaction never reached its statement")
	return nil
}
