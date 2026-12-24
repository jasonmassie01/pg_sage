package api

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Each requested finding gets its own 20-row history. A hot finding
// must not crowd out other findings or force a scan of the action log.
// Durable verification is exercised by TestNeutralActionIsInconclusiveOnRecommendationsAndCases.
func TestCaseActionHistoryBoundsEachFinding(t *testing.T) {
	ctx := t.Context()
	pool := auditPool(t, "case_histories")
	at := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	_, err := pool.Exec(ctx, `INSERT INTO sage.action_log
 (id,finding_id,executed_at,action_type,sql_executed,outcome)
 SELECT g,CASE WHEN g <= 20000 THEN 12 WHEN g <= 20002 THEN 13 ELSE 99 END,
 $1::timestamptz - CASE WHEN g=20000 THEN interval '1 day' ELSE interval '0' END,
 'vacuum','VACUUM public.orders','success' FROM generate_series(1,20500) g`, at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE sage.action_log`); err != nil {
		t.Fatal(err)
	}
	ids := []int{13, 12, 13, 404}
	logs, err := queryActionLogsByFindingIDs(ctx, pool, ids)
	if err != nil || len(logs) != 2 || len(logs[12]) != 20 || len(logs[13]) != 2 {
		t.Fatalf("requested finding histories: %d keys, %d and %d actions, err=%v",
			len(logs), len(logs[12]), len(logs[13]), err)
	}
	for finding, top := range map[int]int{12: 19999, 13: 20002} {
		for i, row := range logs[finding] {
			a := caseActionFromActionLog(row)
			if a.ID != "log:"+strconv.Itoa(top-i) || a.Type != "vacuum" || a.Status != "success" ||
				a.VerificationStatus != "applied" || a.ProposedAt == nil ||
				!a.ProposedAt.Equal(at) {
				t.Fatalf("finding %d offset %d: %+v", finding, i, a)
			}
			if _, ok := row["sql_executed"]; ok {
				t.Fatal("read unused SQL for a case timeline")
			}
		}
	}
	assertCaseHistoryReadsOnlyPage(t, pool, ids)
}

func assertCaseHistoryReadsOnlyPage(t *testing.T, pool *pgxpool.Pool, ids []int) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, err := testdb.XactScansOf(ctx, tx, "sage.action_log")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, caseActionHistorySQL, ids)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for rows.Next() {
		count++
	}
	rows.Close()
	if rows.Err() != nil || count != 22 {
		t.Fatalf("history rows=%d err=%v", count, rows.Err())
	}
	after, err := testdb.XactScansOf(ctx, tx, "sage.action_log")
	if err != nil {
		t.Fatal(err)
	}
	delta := after.Minus(before)
	if delta.Seq != 0 || delta.IndexFetch > int64(count) {
		t.Fatalf("read %+v for %d history rows, want only matching rows", delta, count)
	}
}

// No shared client state. Query cancellation checks failure propagation,
// while PostgreSQL handles concurrent updates under its statement snapshot.
func TestCaseActionHistoryMissingAndCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := queryActionLogsByFindingIDs(ctx, nil, []int{1}); err != nil || len(got) != 0 || got == nil {
		t.Fatalf("nil pool history = %v, %v", got, err)
	}
	pool := auditPool(t, "case_history_cancel")
	if got, err := queryActionLogsByFindingIDs(ctx, pool, nil); err != nil || len(got) != 0 || got == nil {
		t.Fatalf("empty history = %v, %v", got, err)
	}
	got, err := queryActionLogsByFindingIDs(ctx, pool, []int{1})
	if !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("cancelled history = %v, %v", got, err)
	}
}
