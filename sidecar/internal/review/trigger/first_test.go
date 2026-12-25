package trigger

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
)

func TestFirstReviewInputAndStorageFailures(t *testing.T) {
	ctx := t.Context()
	s := NewStore(nil)
	if _, err := s.FirstStatus(ctx, "shop"); !errors.Is(err, ErrNoStore) {
		t.Fatalf("read without a store: %v", err)
	}
	if made, err := s.RequestFirst(ctx, "shop", 1); made || !errors.Is(err, ErrNoStore) {
		t.Fatalf("request without a store = %v, %v", made, err)
	}
}

func TestFirstReviewDB_Coverage(t *testing.T) {
	pool, ctx := livePool(t, "first_coverage")
	now := time.Now().UTC().Truncate(time.Hour)
	h := histstore.Resolve(pool)
	empty, err := ReadCoverage(ctx, h, now)
	if err != nil || empty.Hours != 0 || empty.Ready || empty.OldestHour != nil ||
		empty.RequiredHours != 269 || empty.WindowHours != 336 {
		t.Fatalf("empty coverage = %+v, %v", empty, err)
	}
	seedCoverage(t, ctx, pool, now, 336, 267)
	partial, err := ReadCoverage(ctx, h, now)
	if err != nil || partial.Ready || partial.Hours != 268 || partial.OldestHour == nil ||
		!partial.OldestHour.Equal(now.Add(-336*time.Hour)) {
		t.Fatalf("268/336 = %+v, %v", partial, err)
	}
	full, err := ReadCoverage(ctx, h, now.Add(-time.Hour))
	if err != nil || full.Ready || full.Hours != 267 {
		t.Fatalf("shifted window includes current or future hours: %+v, %v", full, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE sage.query_rollup_coverage SET hour = $1
	  WHERE hour = $2`, now.Add(-268*time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	seedCoverage(t, ctx, pool, now, 1, 1)
	full, err = ReadCoverage(ctx, h, now)
	if err != nil || full.Hours != 269 || !full.Ready {
		t.Fatalf("covered window = %+v, %v", full, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ReadCoverage(cancelled, h, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read = %v", err)
	}
}

func firstGrade(t *testing.T, s *Store, db string) {
	t.Helper()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO sage.review_run
	  (database_name, kind, rubric_version, status, finished_at)
	  VALUES ($1,'grade','v','partial',now())`, db)
	if err != nil {
		t.Fatal(err)
	}
}

func TestFirstReviewDB_AuthorityAndTransitions(t *testing.T) {
	pool, ctx := livePool(t, "first_status")
	s := NewStore(pool)
	for _, tc := range []struct {
		db   string
		user int
		want error
	}{
		{"", 3, ErrInvalid}, {"shop", -1, ErrInvalid}, {"shop", 0, ErrInvalid},
		{"shop", 3, ErrFirstUnavailable},
	} {
		made, err := s.RequestFirst(ctx, tc.db, tc.user)
		if made || !errors.Is(err, tc.want) {
			t.Fatalf("%+v: created=%v err=%v", tc, made, err)
		}
	}
	firstGrade(t, s, "shop")
	seedReview(t, ctx, pool, "other", t0)
	state, err := s.FirstStatus(ctx, "shop")
	if err != nil || state.State != "ready" || state.LastReview != nil {
		t.Fatalf("shop=%+v, %v", state, err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO sage.review_run
	  (database_name, kind, rubric_version) VALUES ('shop','review','v')`); err != nil {
		t.Fatal(err)
	}
	state, err = s.FirstStatus(ctx, "shop")
	if err != nil || state.State != "running" {
		t.Fatalf("running=%+v, %v", state, err)
	}
	if made, err := s.RequestFirst(ctx, "shop", 3); made || !errors.Is(err, ErrFirstUnavailable) {
		t.Fatalf("running review was duplicated = %v, %v", made, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if made, err := s.RequestFirst(cancelled, "shop", 3); made || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request = %v, %v", made, err)
	}
}

func TestFirstReviewDB_RequestAndDiscoveryRace(t *testing.T) {
	pool, ctx := livePool(t, "first_race")
	s, hub := NewStore(pool), NewHub()
	for _, db := range []string{"discover-first", "request-first", "concurrent"} {
		firstGrade(t, s, db)
		hub.Register(db, s, 1<<30)
		if db == "discover-first" {
			if err := hub.Enrolled(ctx, db, nil); err != nil {
				t.Fatal(err)
			}
		}
		if db == "request-first" {
			if made, err := s.RequestFirst(ctx, db, 73); !made || err != nil {
				t.Fatalf("initial request = %v, %v", made, err)
			}
		}
		results := make(chan error, 12)
		for i := range 12 {
			go func() {
				if i%2 == 0 {
					results <- hub.Enrolled(ctx, db, nil)
					return
				}
				_, err := s.RequestFirst(ctx, db, i)
				results <- err
			}()
		}
		for range 12 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		rows, err := s.Pending(ctx, db)
		if err != nil || len(rows) != 1 || rows[0].Kind != KindEnrollment {
			t.Fatalf("%s queued %+v: %v", db, rows, err)
		}
		if db == "request-first" && (rows[0].Key != "requested" ||
			fmt.Sprint(rows[0].Detail["requested_by"]) != "73") {
			t.Fatalf("first request lost attribution: %+v", rows[0])
		}
	}
}

func TestFirstReviewDB_PendingAndClaimedReviewsKeepTheirTiming(t *testing.T) {
	pool, ctx := livePool(t, "first_pending")
	s := NewStore(pool)
	firstGrade(t, s, "shop")
	id := fire(t, ctx, s, "shop", KindCostGrowth, t0)
	assertJoined := func() {
		t.Helper()
		made, err := s.RequestFirst(ctx, "shop", 1)
		if made || err != nil {
			t.Fatalf("wanted coalesced request, got %v, %v", made, err)
		}
		v, err := s.FirstStatus(ctx, "shop")
		if err != nil || v.State != "queued" || v.FiredAt == nil || !v.FiredAt.Equal(t0) {
			t.Fatalf("pending=%+v, %v", v, err)
		}
	}
	assertJoined()
	if _, err := s.Claim(ctx, "shop", []int64{id}, "leader", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	assertJoined()
	if got := states(t, ctx, pool); len(got) != 1 || got[id] != "claimed run=0 into=0" {
		t.Fatalf("claim changed: %v", got)
	}
}

func TestFirstReviewDB_RealSchedulerHonorsIntervalOnce(t *testing.T) {
	pool, ctx := livePool(t, "first_due")
	s := NewStore(pool)
	firstGrade(t, s, "shop")
	made, err := s.RequestFirst(ctx, "shop", 5)
	if !made || err != nil {
		t.Fatalf("created=%v, %v", made, err)
	}
	queue, err := s.Pending(ctx, "shop")
	if err != nil || len(queue) != 1 || queue[0].FiredAt.IsZero() {
		t.Fatalf("queue=%+v, %v", queue, err)
	}
	c := &clock{now: queue[0].FiredAt.Add(24*time.Hour - time.Second)}
	rv := &sqlReviewer{pool: pool}
	sched := scheduler(s, "shop", "leader", rv, c)
	res, err := sched.Tick(ctx)
	if err != nil || res.RunID != 0 || rv.calls != 0 {
		t.Fatalf("early run=%+v, %v", res, err)
	}
	c.set(queue[0].FiredAt.Add(24 * time.Hour))
	res, err = sched.Tick(ctx)
	if err != nil || res.RunID <= 0 || rv.calls != 1 || len(res.Triggers) != 1 ||
		res.Triggers[0].Key != "requested" {
		t.Fatalf("due=%+v, %v", res, err)
	}
	if made, err := s.RequestFirst(ctx, "shop", 6); made || !errors.Is(err, ErrFirstUnavailable) {
		t.Fatalf("repeated completed request = %v, %v", made, err)
	}
	next, err := sched.Tick(ctx)
	if err != nil || next.RunID != 0 || rv.calls != 1 {
		t.Fatalf("duplicate=%+v, %v", next, err)
	}
}

func TestFirstReviewDB_QueueReadFailureAndContention(t *testing.T) {
	pool, ctx := livePool(t, "first_block")
	s := NewStore(pool)
	firstGrade(t, s, "shop")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('sage.enroll.shop',0))`)
	if err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	made, err := s.RequestFirst(limited, "shop", 17)
	if made || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queue contention = %v, %v", made, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Pending(ctx, "shop")
	if err != nil || len(rows) != 0 {
		t.Fatalf("timed out enrollment reached the queue: %+v, %v", rows, err)
	}
	_, err = pool.Exec(ctx, `ALTER TABLE sage.review_trigger RENAME TO unavailable_queue`)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s.FirstStatus(ctx, "shop"); err == nil || v.State == "ready" {
		t.Fatalf("missing queue produced a ready result: %+v, %v", v, err)
	}
	made, err = s.RequestFirst(ctx, "shop", 17)
	if made || err == nil || errors.Is(err, ErrFirstUnavailable) {
		t.Fatalf("missing queue masked a storage failure: %v, %v", made, err)
	}
}

func TestFirstReviewDB_InvestigationBlocksLateDuplicate(t *testing.T) {
	pool, ctx := livePool(t, "first_investigated")
	s := NewStore(pool)
	run := seedReview(t, ctx, pool, "shop", t0)
	_, err := pool.Exec(ctx, `INSERT INTO sage.review_investigation
	  (run_id,database_name,profile,model,prompt,state,owner,lease_until,deadline,
	   next_wake,remaining_calls,remaining_tokens)
	  VALUES($1,'shop','review_telemetry_v1','disabled','v1','waiting_observation',
	   'leader',now(),now()+interval '1 day',now()+interval '1 hour',10,100000)`, run)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.FirstStatus(ctx, "shop")
	if err != nil || v.State != "reviewed" || v.LastReview == nil || !v.LastReview.Equal(t0) {
		t.Fatalf("existing investigation=%+v, %v", v, err)
	}
	made, err := s.RequestFirst(ctx, "shop", 1)
	if made || !errors.Is(err, ErrFirstUnavailable) {
		t.Fatalf("late duplicate accepted=%v, %v", made, err)
	}
	rows, err := s.Pending(ctx, "shop")
	if err != nil || len(rows) != 0 {
		t.Fatalf("late request changed queue: %+v, %v", rows, err)
	}
}
