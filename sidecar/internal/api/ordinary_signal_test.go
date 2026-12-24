package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
)

func startOrdinarySleeper(t *testing.T, fx *cardFixture) (int, <-chan error) {
	t.Helper()
	cfg := fx.pool.Config().ConnConfig.Copy()
	cfg.RuntimeParams["application_name"] = "ordinary_fixture"
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	t.Cleanup(cancel)
	pid := int(conn.PgConn().PID())
	done := make(chan error, 1)
	go func() {
		defer conn.Close(context.Background())
		_, err := conn.Exec(ctx, "SELECT pg_sleep(10)")
		done <- err
	}()
	return pid, done
}

func currentOrdinaryQuery(t *testing.T, fx *cardFixture, pid int) map[string]any {
	t.Helper()
	var a, b time.Time
	var id int64
	var query, app string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		err := fx.pool.QueryRow(t.Context(), `SELECT backend_start,query_start,
			COALESCE(query_id,0),query,application_name FROM pg_stat_activity
			WHERE pid=$1 AND wait_event='PgSleep' AND state='active'`, pid).
			Scan(&a, &b, &id, &query, &app)
		if err == nil {
			return map[string]any{"pid": pid, "backend_start": a, "query_start": b,
				"query_id": id, "query": query, "app_name": app, "root_blocker_state": "active"}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("fixture did not start its sleep")
	return nil
}

func ordinaryHTTPFinding(t *testing.T, fx *cardFixture, pid int,
	detail map[string]any) (int, string) {
	t.Helper()
	fx.exec.WithDatabaseName("orders")
	a := analyzer.New(fx.pool, config.DefaultConfig(), nil, nil, nil, nil, nil,
		func(string, string, ...any) {})
	a.WithDatabaseName("orders")
	sql := fmt.Sprintf("SELECT pg_cancel_backend(%d);", pid)
	f := analyzer.Finding{Category: "lock_chain", ObjectType: "lock", Title: "test waiter",
		ObjectIdentifier: fmt.Sprintf("pid:%d", pid), Severity: "critical", RecommendedSQL: sql,
		Detail: detail, ActionRisk: "moderate"}
	err := a.RunOutOfCycle(t.Context(), func(context.Context) (analyzer.OutOfCycle, bool, error) {
		return analyzer.OutOfCycle{Findings: []analyzer.Finding{f},
			Incomplete: []string{f.Category}}, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var id int
	err = fx.pool.QueryRow(t.Context(), `SELECT id FROM sage.findings
		WHERE category=$1 AND object_identifier=$2 AND status='open'`,
		f.Category, f.ObjectIdentifier).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id, sql
}

func ordinaryHTTPCall(t *testing.T, h http.HandlerFunc, id int, sql, gen string) (int, string) {
	t.Helper()
	args := map[string]any{"database": "orders", "finding_id": id, "sql": sql}
	if gen != "" {
		args["signal_generation"] = gen
	}
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	w := doRequestWithUser(h, "POST", "/api/v1/actions/execute", string(b), operatorUser())
	return w.Code, w.Body.String()
}

// Only synthetic sessions created by this fixture after GET are eligible.
func TestOrdinarySignalManualEcho(t *testing.T) {
	for _, mode := range []string{"standalone", "fleet"} {
		t.Run(mode, func(t *testing.T) {
			fx := newCardFixture(t)
			h := manualExecuteHandler(fx.exec)
			if mode == "fleet" {
				h = fleetManualExecuteHandler(fx.mgr)
			}
			pid, done := startOrdinarySleeper(t, fx)
			id, sql := ordinaryHTTPFinding(t, fx, pid, currentOrdinaryQuery(t, fx, pid))
			row, err := queryFindingByID(t.Context(), fx.pool, strconv.Itoa(id))
			if err != nil {
				t.Fatal(err)
			}
			detail, ok := row["detail"].(map[string]any)
			gen, _ := detail["signal_generation"].(string)
			if !ok || gen == "" {
				t.Fatal("GET did not expose an operator confirmation")
			}
			for _, bad := range []string{"", "obsolete", "v1:" + strings.Repeat("0", 64)} {
				code, body := ordinaryHTTPCall(t, h, id, sql, bad)
				if code != 409 || !strings.Contains(strings.ToLower(body), "review") ||
					strings.Contains(body, "pg_sleep") || strings.Contains(body, gen) {
					t.Fatalf("expected safe conflict before approval, got status %d", code)
				}
			}
			var n int
			err = fx.pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.execution_attempt
				WHERE finding_id=$1`, id).Scan(&n)
			if err != nil || n != 0 {
				t.Fatalf("stale attempts %d, err %v", n, err)
			}
			code, body := ordinaryHTTPCall(t, h, id, sql, gen)
			if code != 200 || !strings.Contains(body, "action_log_id") {
				t.Fatalf("reviewed execution status %d, body %s", code, body)
			}
			var dbErr *pgconn.PgError
			if err := <-done; !errors.As(err, &dbErr) || dbErr.Code != "57014" {
				t.Fatalf("fixture query did not receive cancellation, err %v", err)
			}
		})
	}
}
