package coordinator

import (
	"errors"
	"strconv"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/schema"
)

func readEpisode(t *testing.T, c *Coordinator, id int64, state string) *View {
	t.Helper()
	v, err := ByID(t.Context(), c.Pool, c.Database, id)
	if err != nil || v == nil || v.State != state {
		t.Fatalf("expected %d %s: %+v %v", id, state, v, err)
	}
	return v
}

func startWaiting(t *testing.T, c *Coordinator, id int64) *View {
	t.Helper()
	if err := c.Run(t.Context(), rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "waiting_observation")
	o := v.Observation
	if o == nil || o.Collection == nil || o.Collection.ID == "" ||
		o.Collection.State != "collecting" || o.Collection.Source != "sage.query_rollup_hourly" ||
		o.Collection.Policy != "existing_rollups_only" || o.RequiredHours != 2 ||
		o.StartedAt.IsZero() || !o.ExpiresAt.After(o.StartedAt) || v.NextWake == nil {
		t.Fatalf("missing bounded collection: %+v", o)
	}
	return v
}

func anotherGrade(t *testing.T, c *Coordinator) int64 {
	t.Helper()
	var id int64
	err := c.Pool.QueryRow(t.Context(), `INSERT INTO sage.review_run
  (database_name,kind,rubric_version,status,finished_at)
  VALUES ($1,'review','v1','done',now()) RETURNING id`, c.Database).Scan(&id)
	if err != nil || id <= 0 {
		t.Fatalf("second grade %d: %v", id, err)
	}
	return id
}

func TestOperatorPauseFencesLiveReadsAndSettlement(t *testing.T) {
	c, id := fixture(t)
	ctx := t.Context()
	e, err := c.claim(ctx, id)
	if err != nil || e == nil {
		t.Fatalf("first claim: %+v %v", e, err)
	}
	if err = e.reserve(ctx, 1, 100); err != nil {
		t.Fatal(err)
	}
	assertPauseOnce(t, c, id)
	v := readEpisode(t, c, id, "waiting_operator")
	if v.NextWake != nil || v.Revision != e.Revision+1 || v.Reason == "" {
		t.Fatalf("pause receipt: %+v", v)
	}
	if err = e.reserve(ctx, 1, 1); !errors.Is(err, ErrFence) {
		t.Fatalf("stale read budget: %v", err)
	}
	if err = e.finish(ctx, "concluded", ""); !errors.Is(err, ErrFence) {
		t.Fatalf("stale settlement: %v", err)
	}
	if ep, err := c.claim(ctx, 0); ep != nil || err != nil {
		t.Fatalf("leader ignored pause: %+v %v", ep, err)
	}
	if ep, err := c.claim(ctx, anotherGrade(t, c)); ep != nil || err != nil {
		t.Fatalf("competing owner while paused: %+v %v", ep, err)
	}
	if err = Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
		t.Fatal(err)
	}
	readEpisode(t, c, id, "queued")
	c.Owner = "replacement"
	next, err := c.claim(ctx, 0)
	if err != nil || next == nil || next.RunID != id || next.Revision <= v.Revision ||
		next.Calls != e.Calls || next.Tokens != e.Tokens {
		t.Fatalf("reclaim after operator: %+v %v", next, err)
	}
}

func assertPauseOnce(t *testing.T, c *Coordinator, id int64) {
	t.Helper()
	ctx := t.Context()
	if err := Control(ctx, c.Pool, "hidden", id, "pause"); !errors.Is(err, ErrTransition) {
		t.Fatalf("wrong database allowed: %v", err)
	}
	errs := make(chan error, 2)
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() { errs <- Control(ctx, c.Pool, c.Database, id, "pause") })
	}
	group.Wait()
	first, second := <-errs, <-errs
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrTransition) {
		t.Fatalf("competing pauses: %v, %v", first, second)
	}
}

func TestObservationReattachmentPreservesProgressAndExpiry(t *testing.T) {
	c, id := fixture(t)
	ctx := t.Context()
	_, err := c.Pool.Exec(ctx, `INSERT INTO sage.query_rollup_hourly
  (queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,temp_blks_read,
   temp_blks_written,wal_bytes,epoch_break,pairs)
  VALUES(7,date_trunc('hour',now(),'UTC')-interval '1 hour',10,100,1,0,0,0,0,0,false,1)`)
	if err != nil {
		t.Fatal(err)
	}
	before := startWaiting(t, c, id)
	o := before.Observation
	if !o.ExpiresAt.After(before.Deadline) || o.Collection.ID != strconv.FormatInt(id, 10) ||
		o.Collection.ObservedHours != 1 || o.Collection.ObservedUntil == nil ||
		o.Evidence.QueryID != "" {
		t.Fatalf("one hour must remain partial: %+v", o.Collection)
	}
	if err = Control(ctx, c.Pool, c.Database, id, "pause"); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Pool.Exec(ctx, `UPDATE sage.review_investigation SET deadline=now()
  WHERE run_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err = Control(ctx, c.Pool, c.Database, id, "resume"); !errors.Is(err, ErrTransition) {
		t.Fatalf("operator restored an expired task: %v", err)
	}
	if err = c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err = schema.Bootstrap(ctx, c.Pool); err != nil {
		t.Fatal(err)
	}
	expired := readEpisode(t, c, id, "expired")
	if expired.Observation.State != "expired" || expired.Observation.Collection.State != "collecting" {
		t.Fatalf("expired task altered collector: %+v", expired.Observation)
	}
	after := startWaiting(t, c, anotherGrade(t, c))
	assertSameCollection(t, o, after.Observation)
	completeExisting(t, c, after, id)
}

func assertSameCollection(t *testing.T, a, b *ObservationView) {
	t.Helper()
	if a.Collection.ID != b.Collection.ID || !a.StartedAt.Equal(b.StartedAt) ||
		!a.ExpiresAt.Equal(b.ExpiresAt) || b.Collection.ObservedHours != 1 {
		t.Fatalf("collection restarted, duplicated or extended: %+v / %+v", a, b)
	}
}

func completeExisting(t *testing.T, c *Coordinator, v *View, expiredID int64) {
	t.Helper()
	ctx := t.Context()
	_, err := c.Pool.Exec(ctx, `INSERT INTO sage.query_rollup_hourly
  (queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,temp_blks_read,
   temp_blks_written,wal_bytes,epoch_break,pairs)
  VALUES(7,date_trunc('hour',now(),'UTC')-interval '2 hours',10,50,1,0,0,0,0,0,false,1)`)
	if err != nil {
		t.Fatal(err)
	}
	// The regular scheduler may claim due work without any operator action.
	_, err = c.Pool.Exec(ctx, `UPDATE sage.review_investigation SET next_wake=now()
  WHERE run_id=$1`, v.RunID)
	if err != nil {
		t.Fatal(err)
	}
	c.Owner = "replacement"
	if err = c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	done := readEpisode(t, c, v.RunID, "concluded")
	o := done.Observation
	if o == nil || o.Collection == nil || o.Collection.ID != v.Observation.Collection.ID ||
		o.Collection.State != "complete" || o.Collection.ObservedHours != 2 ||
		o.Evidence.QueryID != "7" || o.Evidence.Ratio != 2 || done.RemainingCalls >= v.RemainingCalls {
		t.Fatalf("scheduled wake unresolved: %+v", o)
	}
	expired := readEpisode(t, c, expiredID, "expired")
	if expired.Discovery.QueryID != "" || expired.Observation.Evidence.QueryID != "" ||
		expired.Observation.State != "expired" || expired.Observation.Collection.State != "complete" {
		t.Fatalf("new evidence promoted an expired review: %+v", expired)
	}
}

func TestObservationPermissionAndIdentityRevalidation(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"expired", `UPDATE sage.review_collection SET expires_at=now() WHERE origin_run_id=$1`},
		{"role", `UPDATE sage.review_investigation SET reviewer_oid=0 WHERE run_id=$1`},
		{"database", `UPDATE sage.review_investigation SET database_oid=0 WHERE run_id=$1`},
		{"actor", `UPDATE sage.review_investigation SET actor='other' WHERE run_id=$1`},
		{"history", `UPDATE sage.review_investigation SET history_id=999 WHERE run_id=$1`},
		{"target", `UPDATE sage.review_observation SET target='unsupported' WHERE run_id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, id := fixture(t)
			ctx := t.Context()
			v := startWaiting(t, c, id)
			if err := Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Pool.Exec(ctx, tc.change, id); err != nil {
				t.Fatal(err)
			}
			if err := c.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			got := readEpisode(t, c, id, "inconclusive")
			if got.RemainingCalls != v.RemainingCalls || got.Plan != nil ||
				got.Observation.LastError == "" || got.NextWake != nil {
				t.Fatalf("invalidated observation reused or lost cause: %+v", got)
			}
			if tc.name == "expired" && got.Observation.Collection.State != "expired" {
				t.Fatalf("expiry silently extended: %+v", got.Observation)
			}
			next := startWaiting(t, c, anotherGrade(t, c))
			if next.Observation.Collection.ID == v.Observation.Collection.ID {
				t.Fatalf("invalidated collection reused: %+v", next.Observation)
			}
		})
	}
}

func TestOperatorPauseCancellationAndDisable(t *testing.T) {
	for _, action := range []string{"cancel", "disable"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			c, id := fixture(t)
			startWaiting(t, c, id)
			assertPauseOnce(t, c, id)
			var err error
			if action == "cancel" {
				err = Control(ctx, c.Pool, c.Database, id, "cancel")
			} else {
				c.Config.Review.DeepReview.Enabled = false
				err = c.Resume(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			v := readEpisode(t, c, id, "cancelled")
			if v.NextWake != nil || v.Observation == nil || v.Observation.State != "cancelled" ||
				v.Observation.Collection.State != "cancelled" {
				t.Fatalf("active after %s: %+v", action, v)
			}
			if err = Control(ctx, c.Pool, c.Database, id, "resume"); !errors.Is(err, ErrTransition) {
				t.Fatalf("revived cancellation: %v", err)
			}
		})
	}
}
