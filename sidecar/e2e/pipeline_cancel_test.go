//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/backendguard"
	"github.com/pg-sage/sidecar/internal/executor"
)

func startPipelineSleeper(t *testing.T) (int, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	victim, err := pgx.Connect(ctx, pipelineURL(t))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	pid := int(victim.PgConn().PID())
	errCh := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := victim.Exec(ctx, "SELECT pg_sleep(30)")
		errCh <- err
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if err := victim.Close(context.Background()); err != nil {
			t.Errorf("close test sleeper: %v", err)
		}
	})
	return pid, errCh
}

func pipelineCancelFinding(t *testing.T, pool *pgxpool.Pool, pid int) analyzer.Finding {
	t.Helper()
	var start, backendStart time.Time
	var query, app string
	var queryID int64
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		err := pool.QueryRow(t.Context(), `SELECT query_start, backend_start,
			COALESCE(query_id,0), LEFT(query,200), application_name
			FROM pg_stat_activity
			WHERE pid=$1 AND datname=current_database() AND state='active'
			  AND wait_event='PgSleep' AND query='SELECT pg_sleep(30)'`, pid).
			Scan(&start, &backendStart, &queryID, &query, &app)
		if err == nil {
			break
		}
		if err != pgx.ErrNoRows {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if start.IsZero() {
		t.Fatal("victim did not become active")
	}
	return analyzer.Finding{
		Category: "runaway_query", Severity: "warning", ObjectType: "backend",
		ObjectIdentifier: fmt.Sprintf("pid:%d", pid), Title: "runaway query",
		RecommendedSQL: fmt.Sprintf("SELECT pg_cancel_backend(%d);", pid), ActionRisk: "moderate",
		// Same evidence the production runaway detector emits; the executor
		// re-verifies pid + backend_start + query identity before signaling.
		Detail: map[string]any{"pid": pid, "query_id": queryID, "query_start": start,
			"backend_start": backendStart, "query": query, "app_name": app},
	}
}

// Publish this one observation through the production binder. Direct upsert
// would omit the statement identity from the finding and its recommendation.
func publishPipelineCancel(t *testing.T, an *analyzer.Analyzer, ex *executor.Executor,
	f analyzer.Finding) {
	t.Helper()
	err := an.RunOutOfCycle(t.Context(), func(context.Context) (analyzer.OutOfCycle, bool, error) {
		return analyzer.OutOfCycle{
			Findings: []analyzer.Finding{f}, Incomplete: []string{f.Category},
		}, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ex.RunCycle(t.Context(), false)
}

type cancelReview struct {
	id         int
	database   string
	generation string
}

func readCancelReview(t *testing.T, pool *pgxpool.Pool, ex *executor.Executor,
	f analyzer.Finding) cancelReview {
	t.Helper()
	db, _ := pipelineDatabases.Load(ex)
	name, _ := db.(string)
	if name == "" {
		t.Fatal("missing pipeline database identity")
	}
	review := cancelReview{database: name}
	err := pool.QueryRow(t.Context(), `SELECT f.id, f.detail->>'signal_generation'
		FROM sage.findings f JOIN sage.recommendation r ON r.finding_id=f.id
		JOIN sage.recommendation_revision v ON v.recommendation_id=r.id AND v.revision=r.revision
		WHERE r.database_name=$1 AND f.category=$2 AND f.object_identifier=$3
		  AND f.status='open' AND r.state='proposed'
		  AND f.recommended_sql=$4 AND v.forward_sql=f.recommended_sql
		  AND v.preconditions->>'signal_generation'=f.detail->>'signal_generation'`,
		name, f.Category, f.ObjectIdentifier, f.RecommendedSQL).Scan(&review.id, &review.generation)
	if err != nil || review.id <= 0 || review.generation == "" {
		t.Fatalf("expected matching scoped finding and recommendation, err=%v", err)
	}
	return review
}

// Model an earlier review of the same query and backend, leaving both
// the published observation and the active test session untouched.
func (r cancelReview) stale(t *testing.T, f analyzer.Finding) string {
	t.Helper()
	older := maps.Clone(f.Detail)
	older["query_start"] = older["backend_start"]
	raw, err := json.Marshal(older)
	if err != nil {
		t.Fatal(err)
	}
	stale := backendguard.SignalGeneration(r.database, f.Category, f.RecommendedSQL, raw)
	if stale == "" || stale == r.generation {
		t.Fatal("expected a distinct earlier statement identity")
	}
	return stale
}

func (r cancelReview) checkUnchanged(t *testing.T, pool *pgxpool.Pool, f analyzer.Finding) {
	t.Helper()
	var attempts, actions int
	var untouched, running bool
	err := pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM sage.execution_attempt WHERE finding_id=$1),
		(SELECT count(*) FROM sage.action_log WHERE finding_id=$1),
		EXISTS (SELECT FROM sage.recommendation WHERE finding_id=$1 AND database_name=$2
			AND state='proposed' AND attempt_count=0 AND approved_by IS NULL),
		EXISTS (SELECT FROM pg_stat_activity WHERE pid=$3 AND datname=current_database()
			AND backend_start=$4 AND query_start=$5 AND wait_event='PgSleep' AND state='active')`,
		r.id, r.database, f.Detail["pid"], f.Detail["backend_start"], f.Detail["query_start"]).
		Scan(&attempts, &actions, &untouched, &running)
	if err != nil || attempts != 0 || actions != 0 || !untouched || !running {
		t.Fatalf("pre-approval attempts=%d actions=%d unclaimed=%t active=%t err=%v",
			attempts, actions, untouched, running, err)
	}
}

func (r cancelReview) checkReceipt(t *testing.T, pool *pgxpool.Pool, operator int,
	action int64, sql string) {
	t.Helper()
	var attempts, actions, matched int
	err := pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM sage.execution_attempt WHERE finding_id=$1),
		(SELECT count(*) FROM sage.action_log WHERE finding_id=$1),
		count(*) FROM sage.execution_attempt e
		JOIN sage.action_log a ON a.id=e.action_id AND a.finding_id=e.finding_id
		JOIN sage.findings f ON f.id=e.finding_id AND f.action_log_id=a.id
		WHERE f.id=$1 AND f.status='resolved' AND e.database_name=$2
		  AND e.state='recorded' AND a.id=$3 AND a.approved_by=$4 AND a.sql_executed=$5`,
		r.id, r.database, action, operator, sql).Scan(&attempts, &actions, &matched)
	if err != nil || attempts != 1 || actions != 1 || matched != 1 {
		t.Fatalf("approved attempts=%d actions=%d matched=%d err=%v",
			attempts, actions, matched, err)
	}
}

func approvePipelineCancel(
	t *testing.T, pool *pgxpool.Pool, ex *executor.Executor, f analyzer.Finding,
) {
	t.Helper()
	r := readCancelReview(t, pool, ex, f)
	operator := pipelineCancelOperator(t, pool, r.id)
	for _, generation := range []string{"", r.stale(t, f)} {
		ctx := executor.WithReviewedSignalGeneration(t.Context(), generation)
		id, err := ex.ExecuteManual(ctx, r.id, f.RecommendedSQL, f.RollbackSQL, &operator)
		if id != 0 || !errors.Is(err, executor.ErrBackendEvidenceStale) {
			t.Fatalf("unconfirmed review returned action=%d err=%v", id, err)
		}
		r.checkUnchanged(t, pool, f)
	}
	ctx := executor.WithReviewedSignalGeneration(t.Context(), r.generation)
	id, err := ex.ExecuteManual(ctx, r.id, f.RecommendedSQL, f.RollbackSQL, &operator)
	if err != nil || id <= 0 {
		t.Fatalf("approved action: action=%d err=%v", id, err)
	}
	r.checkReceipt(t, pool, operator, id, f.RecommendedSQL)
}

func pipelineQueryCancelled(err error) bool {
	var dbErr *pgconn.PgError
	return errors.As(err, &dbErr) && dbErr.Code == "57014" &&
		dbErr.Message == "canceling statement due to user request"
}
