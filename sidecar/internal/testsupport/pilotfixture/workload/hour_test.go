//go:build integration

package workload

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

func TestRollupDelayBoundaries(t *testing.T) {
	end := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ until, want time.Duration }{
		{time.Hour - time.Nanosecond, 0},
		{30*time.Second + time.Nanosecond, 0},
		{30 * time.Second, 31 * time.Second},
		{time.Second, 2 * time.Second},
		{time.Nanosecond, time.Second + time.Nanosecond},
		{0, 0},
	} {
		now := end.Add(-tc.until).In(time.FixedZone("NPT", 20700))
		if got := rollupDelay(now); got != tc.want {
			t.Errorf("delay at %v = %s, want %s", now, got, tc.want)
		}
	}
}

// A simulated clock exercises the real timer and cancellation without a wall-clock delay.
func TestRollupHourWaitAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		next := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
		time.Sleep(time.Until(next.Add(-15 * time.Second)))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if at, err := rollupHour(ctx); !errors.Is(err, context.Canceled) || !at.IsZero() {
			t.Fatalf("cancelled wait returned %v, %v", at, err)
		}
		at, err := rollupHour(t.Context())
		if err != nil || !at.Equal(next) || !time.Now().Equal(next.Add(time.Second)) {
			t.Fatalf("anchored %v at %v, want new hour %v after guard: %v", at, time.Now(), next, err)
		}
	})
}

// Keep the regression and matching findings but move the entire measured pair back
// one hour. Only one row is still eligible when the real coordinator investigates.
func TestStaleMeasuredPairCannotAuthorizeChange(t *testing.T) {
	ctx := t.Context()
	f := newMeasuredFixture(t, time.Hour)
	f.Config.Review.DeepReview.ProposalsEnabled = true
	var stale bool
	err := f.Pool.QueryRow(ctx, `SELECT count(*)=2 AND count(DISTINCT queryid)=1
 AND min(calls)=20 AND max(calls)=20 AND bool_and(pairs>0 AND NOT epoch_break)
 AND min(hour)=date_trunc('hour',now(),'UTC')-interval '3 hours'
 AND max(hour)=date_trunc('hour',now(),'UTC')-interval '2 hours'
 FROM sage.query_rollup_hourly`).Scan(&stale)
	if err != nil || !stale {
		t.Fatalf("expected an intact but stale pair: %v %v", stale, err)
	}
	var id int64
	err = f.Pool.QueryRow(ctx, `INSERT INTO sage.review_run(database_name,kind,rubric_version,
 status,finished_at) VALUES(current_database(),'review','v1','done',now()) RETURNING id`).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Run(ctx, rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	v, err := coordinator.ByID(ctx, f.Pool, f.Database, id)
	if err != nil || v == nil || v.State != "waiting_observation" || v.NextWake == nil ||
		v.Observation == nil || v.Observation.RequiredHours != 2 || v.Discovery.Pilot != nil ||
		v.Discovery.QueryID != "" || v.Plan != nil {
		t.Fatalf("expected more data, no decision: %+v %v", v, err)
	}
	link, err := bridge.Propose(ctx, f.Pool, f.Database, id, true)
	if link != nil || err == nil || !strings.Contains(err.Error(), "no fresh concluded discovery") {
		t.Fatalf("stale proposal gate: %+v %v", link, err)
	}
	var empty bool
	err = f.Pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM sage.review_proposal)
 AND NOT EXISTS(SELECT FROM sage.plan)`).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("unexpected proposal or plan: %v %v", empty, err)
	}
	f.AssertIdle(t)
}
