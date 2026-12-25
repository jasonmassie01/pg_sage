package checkup

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Each input belongs to a single report. Parallel calls share no mutable state.
func TestCheckupReceiptReasonsAndFreshness(t *testing.T) {
	t.Parallel()
	now := time.Unix(500, 0)
	s := Spec{ID: "x", Conditions: []string{"x"}}
	for _, row := range []struct {
		code, state, want string
		expires           int64
	}{
		{"access_denied", "failed", "permission", 501},
		{"incomplete", "partial", "only part", 501},
		{"learning", "unavailable", "measurements", 501},
		{"not_applicable", "unavailable", "does not apply", 501},
		{"incomplete", "partial", "out of date", 500},
		{"unknown SQL", "failed", "did not finish", 501},
		{"", "failed", "did not finish", 501},
	} {
		r := Receipt{Reason: row.code, State: row.state, At: now, Expires: time.Unix(row.expires, 0)}
		c := assess(Input{Now: now, Receipts: map[string]Receipt{"x": r}}, s)
		if !strings.Contains(c.Text, row.want) || c.State == "ok" || strings.Contains(c.Text, "SQL") {
			t.Errorf("assess(%+v) = %+v", r, c)
		}
	}
}

func TestCycleReadsScopedReasonAndKeepsNewerEvidence(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.SkipUnlessLive(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err = schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const db = "check_reason_test"
	defer func() {
		_, err := pool.Exec(ctx, `DELETE FROM sage.review_producer_receipt WHERE database_name=$1`, db)
		if err != nil {
			t.Error(err)
		}
	}()
	_, err = pool.Exec(ctx, `INSERT INTO sage.review_producer_receipt
 (database_name,category,version,state,reason,started_at,finished_at,expires_at,uncovered)
 VALUES ($1,'x','v1','partial','access_denied',now(),now(),now()+interval '1 hour',1)`, db)
	if err != nil {
		t.Fatal(err)
	}
	var in Input
	if err = Cycle(ctx, pool, db+"_sibling", &in); err != nil || len(in.Receipts) != 0 {
		t.Fatalf("sibling read %v: %v", in, err)
	}
	if err = Cycle(ctx, pool, db, &in); err != nil || in.Receipts["x"].Reason != "access_denied" ||
		in.Receipts["x"].State != "failed" {
		t.Fatalf("cycle: %+v, %v", in, err)
	}
	in.Receipts["x"] = Receipt{State: "success", At: in.Receipts["x"].At.Add(time.Minute)}
	if err = Cycle(ctx, pool, db, &in); err != nil || in.Receipts["x"].Reason != "" {
		t.Fatalf("old reason replaced new result: %+v, %v", in, err)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if err = Cycle(cancelled, pool, db, &in); err == nil || !strings.Contains(err.Error(), "coverage") {
		t.Fatalf("cancel: %v", err)
	}
}
