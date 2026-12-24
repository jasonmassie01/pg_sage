//go:build cgo

package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// Each mode holds a real ACCESS EXCLUSIVE lock until the tool returns.
// Observe the backend waiting in pg_locks before interrupting the request.
func TestAdaptiveHistoryBlockedReadCleanup(t *testing.T) {
	for _, mode := range []string{"lock_timeout", "caller_cancel", "operator_cancel"} {
		t.Run(mode, func(t *testing.T) {
			ep := historyFixture(t)
			ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
			defer stop()
			blocker := lockHourlyHistory(t, ctx, ep)
			read := ep.historyTool()
			// The largest hour can change if the wait crosses a UTC hour.
			raw := json.RawMessage(`{"hours":4,"sql":"SELECT calls FROM review_hourly WHERE calls=40"}`)
			query, cancel := context.WithCancel(ctx)
			defer cancel()
			finished := make(chan blockedHistory, 1)
			go func() {
				out, err := read(query, raw)
				finished <- blockedHistory{out, err}
			}()
			pid := waitHistoryLock(t, ctx, blocker, finished)
			switch mode {
			case "caller_cancel":
				cancel()
			case "operator_cancel":
				if err := Control(ctx, ep.Pool, ep.Database, ep.RunID, "cancel"); err != nil {
					t.Fatal(err)
				}
			}
			assertBlockedResult(t, mode, finished)
			assertHistoryRelease(t, ctx, ep, blocker, pid)
			assertBlockedReceipt(t, ctx, ep, mode)
			out, err := read(ctx, raw)
			if mode == "operator_cancel" {
				if !errors.Is(err, ErrFence) || out.Evidence != nil {
					t.Fatalf("revived owner: %+v %v", out, err)
				}
				return
			}
			var doc historyResult
			if err != nil || out.Evidence == nil || json.Unmarshal([]byte(out.Text), &doc) != nil ||
				len(doc.Rows) != 1 || doc.Rows[0]["calls"] != 40 {
				t.Fatalf("fresh read after releasing lock: %+v %v", out, err)
			}
		})
	}
}

type blockedHistory struct {
	result agentloop.Output
	err    error
}

func lockHourlyHistory(t *testing.T, ctx context.Context, ep *episode) *pgx.Conn {
	t.Helper()
	// A separate backend holds the lock without using a reviewer pool slot.
	conn, err := pgx.ConnectConfig(ctx, ep.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if err := conn.Close(cleanup); err != nil {
			t.Errorf("close blocking session: %v", err)
		}
	})
	_, err = conn.Exec(ctx, `BEGIN; SET LOCAL lock_timeout='1s'; SET LOCAL statement_timeout='2s';
 SET LOCAL idle_in_transaction_session_timeout='10s';
 LOCK TABLE sage.query_rollup_hourly IN ACCESS EXCLUSIVE MODE`)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func waitHistoryLock(t *testing.T, parent context.Context, blocker *pgx.Conn,
	finished <-chan blockedHistory) int {
	t.Helper()
	ctx, stop := context.WithTimeout(parent, 3*time.Second)
	defer stop()
	timer := time.NewTicker(10 * time.Millisecond)
	defer timer.Stop()
	for {
		var pid int
		err := blocker.QueryRow(ctx, `SELECT coalesce((SELECT pid FROM pg_catalog.pg_locks
 WHERE relation='sage.query_rollup_hourly'::regclass AND NOT granted
 AND mode='AccessShareLock' AND pg_backend_pid()=ANY(pg_blocking_pids(pid))
 LIMIT 1),0)`).Scan(&pid)
		if err != nil {
			t.Fatalf("inspect history waiter: %v", err)
		}
		if pid > 0 {
			return pid
		}
		select {
		case r := <-finished:
			t.Fatalf("history returned without observed blocking: %v", r.err)
		case <-ctx.Done():
			t.Fatal("no waiting history query")
		case <-timer.C:
		}
	}
}

func assertBlockedResult(t *testing.T, mode string, finished <-chan blockedHistory) {
	t.Helper()
	select {
	case r := <-finished:
		if r.result.Evidence != nil || r.result.Text != "" || r.result.Status == "ok" || r.err == nil {
			t.Fatalf("blocked query exposed evidence: %+v %v", r.result, r.err)
		}
		var aborted *agentloop.AbortError
		if errors.As(r.err, &aborted) != (mode != "lock_timeout") {
			t.Fatalf("wrong abort policy for %s: %v", mode, r.err)
		}
		switch mode {
		case "caller_cancel":
			if !errors.Is(r.err, context.Canceled) {
				t.Fatalf("lost cancellation: %v", r.err)
			}
		case "operator_cancel":
			if !errors.Is(r.err, ErrFence) {
				t.Fatalf("stale owner: %v", r.err)
			}
		case "lock_timeout":
			if r.err.Error() != "review history unavailable" {
				t.Fatalf("unsafe lock error: %v", r.err)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked read ran past its lock budget")
	}
}

func assertHistoryRelease(t *testing.T, parent context.Context, ep *episode,
	blocker *pgx.Conn, pid int) {
	t.Helper()
	ctx, stop := context.WithTimeout(parent, 3*time.Second)
	defer stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var free bool
		// The original lock stays held. No waiter may rely on our rollback to finish.
		_, err := blocker.Exec(ctx, "SELECT pg_stat_clear_snapshot()")
		if err != nil {
			t.Fatal(err)
		}
		err = blocker.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM pg_locks WHERE pid=$1
   AND relation='sage.query_rollup_hourly'::regclass)
   AND NOT EXISTS(SELECT FROM pg_stat_activity WHERE pid=$1 AND xact_start IS NOT NULL)`,
			pid).Scan(&free)
		if err != nil {
			t.Fatal(err)
		}
		if free && ep.Pool.Stat().AcquiredConns() == 0 && len(reviewReadSlots) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("history pid=%d free=%v acquired=%d slots=%d", pid, free,
				ep.Pool.Stat().AcquiredConns(), len(reviewReadSlots))
		case <-ticker.C:
		}
	}
	if _, err := blocker.Exec(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
}

func assertBlockedReceipt(t *testing.T, ctx context.Context, ep *episode, mode string) {
	t.Helper()
	v, err := ByID(ctx, ep.Pool, ep.Database, ep.RunID)
	if err != nil || v == nil || v.Plan != nil {
		t.Fatalf("read blocked review: %+v %v", v, err)
	}
	if mode == "operator_cancel" {
		if v.State != "cancelled" || v.Revision <= ep.Revision || len(v.Stages) != 0 {
			t.Fatalf("stale owner wrote evidence: %+v", v)
		}
		return
	}
	if v.State != "investigating" || len(v.Stages) != 1 {
		t.Fatalf("missing failure: %+v", v)
	}
	s := v.Stages[0]
	var failed struct {
		Class   string `json:"error_class"`
		Retry   *bool  `json:"retryable"`
		Details historyResult
	}
	class := "lock_unavailable"
	if mode == "caller_cancel" {
		class = "cancelled"
	}
	if err = json.Unmarshal(s.Output, &failed); err != nil || s.State != "failed" ||
		s.Name != "history_1" || s.Attempt != ep.Revision || s.Reason != "history unavailable" ||
		failed.Class != class || failed.Retry == nil || *failed.Retry != (mode == "lock_timeout") ||
		failed.Details.Profile != historyProfile || failed.Details.Requested != 4 ||
		failed.Details.View != "review_hourly" || failed.Details.Fingerprint == "" ||
		failed.Details.Rows != nil || strings.Contains(string(s.Output), "SQLSTATE") {
		t.Fatalf("wrong %s receipt: %+v %v", mode, s, err)
	}
}

func TestAdaptiveRegressionProbeBlockedCancellation(t *testing.T) {
	ep := historyFixture(t)
	end := time.Now().UTC().Truncate(time.Hour)
	ep.Discovery = Discovery{QueryID: "1", To: &end}
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	blocker := lockHourlyHistory(t, ctx, ep)
	query, cancel := context.WithCancel(ctx)
	defer cancel()
	finished := make(chan blockedHistory, 1)
	go func() {
		out, err := ep.probeTool()(query, json.RawMessage(`{"topic":"regression"}`))
		finished <- blockedHistory{out, err}
	}()
	pid := waitHistoryLock(t, ctx, blocker, finished)
	cancel()
	assertBlockedResult(t, "caller_cancel", finished)
	assertHistoryRelease(t, ctx, ep, blocker, pid)
	var ok bool
	err := ep.Pool.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(stage='probe_1'
 AND state='failed' AND reason='probe unavailable'
 AND output='{"error_class":"cancelled","retryable":false,"details":"regression"}'::jsonb)
 FROM sage.review_stage_run WHERE run_id=$1 AND attempt=$2 AND owner=$3`,
		ep.RunID, ep.Revision, ep.Owner).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("missing cancelled probe receipt: %v %v", ok, err)
	}
}
