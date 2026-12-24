package executor

import (
	"testing"
	"time"
)

func TestRetryWindow(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want time.Duration
	}{
		{-1, 0}, {0, 0}, {1, 15 * time.Minute}, {2, time.Hour}, {3, 3 * time.Hour},
		{4, 24 * time.Hour}, {5, 7 * 24 * time.Hour}, {99, 7 * 24 * time.Hour},
	} {
		if got := retryDelay(tc.n); got != tc.want {
			t.Fatalf("%d failures: %v", tc.n, got)
		}
	}
}

// Each read uses a single database snapshot. Multiple executors still need
// the existing lease before a change starts.
func TestRetryUsesFailureWindow(t *testing.T) {
	pool, ctx := requireDB(t)
	e := stuckExecutor(t, pool)
	var id int64
	err := pool.QueryRow(ctx, `INSERT INTO sage.findings(category,severity,object_type,
  object_identifier,title,detail,recommendation,recommended_sql,status)
  VALUES('stale_statistics','warning','table','retry_window','stats','{}',
  'Analyze','ANALYZE retry_window','open') RETURNING id`).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DELETE FROM sage.action_log WHERE finding_id=$1", id); err != nil {
			t.Error(err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM sage.findings WHERE id=$1", id); err != nil {
			t.Error(err)
		}
	})
	_, err = pool.Exec(ctx, `INSERT INTO sage.action_log(finding_id,action_type,
  sql_executed,outcome,executed_at) SELECT $1,'analyze','ANALYZE retry_window',
  'failed',now()-interval '300 days' FROM generate_series(1,4)`, id)
	if err != nil || e.exceedsMaxRetries(ctx, id) {
		t.Fatalf("historical failures held new work %v", err)
	}
	_, err = pool.Exec(ctx, `UPDATE sage.action_log SET executed_at=now() WHERE finding_id=$1`, id)
	if err != nil || !e.exceedsMaxRetries(ctx, id) {
		t.Fatalf("recent failures reran %v", err)
	}
	var hidden bool
	err = pool.QueryRow(ctx, "SELECT acted_on_at IS NOT NULL FROM sage.findings WHERE id=$1", id).
		Scan(&hidden)
	if err != nil || hidden {
		t.Fatalf("retry pause hid the issue: %v %v", hidden, err)
	}
}
