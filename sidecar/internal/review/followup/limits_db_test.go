package followup

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
)

func TestOneFullIntervalCannotHideTruncation(t *testing.T) {
	p := db(t)
	in := request()
	seed(t, p, in, series{math.MinInt64, 2, 4, 5, 3})
	st := histstore.NewMonitored(p)
	// Exactly 16,384 samples in one interval, well under that in the other.
	extra := func(n int) {
		t.Helper()
		change(t, p, `INSERT INTO sage.query_store (captured_at,queryid,calls,total_exec_time,
            mean_exec_time,stats_epoch)
            SELECT $1::timestamptz,45,i,i,1,$1::timestamptz
            FROM generate_series(1,$2::int) AS i`, *in.ExecutedAt, n)
	}
	extra(16384 - 30)
	r := Read(t.Context(), st, in)
	if r.Problem != "" || r.Observation == nil || r.Observation.Target == nil ||
		r.Observation.Target.AfterMS != 3 || r.Observation.Peers.Observed != 1 ||
		r.Observation.Peers.Matched != 0 {
		t.Fatalf("at limit %+v", r)
	}
	extra(1)
	r = Read(t.Context(), st, in)
	problem(t, 1, r)
	if !strings.Contains(r.Problem, "limit") {
		t.Fatalf("interval truncation %+v", r)
	}
}

func TestBurstsDoNotCountAsIndependentMinutes(t *testing.T) {
	p := db(t)
	in := request()
	seed(t, p, in, series{math.MinInt64, 2, 0, 5, 0}, series{17, 2, 4, 2, 5})
	change(t, p, `INSERT INTO sage.query_store(captured_at,queryid,calls,
        total_exec_time,mean_exec_time,stats_epoch)
        SELECT $1::timestamptz+(i*170+j)*interval '1 second',$2,100000+i*3+j,
         100000+i*3+j,1,$3::timestamptz
        FROM generate_series(0,10) i,generate_series(0,2) j`,
		*in.ExecutedAt, int64(math.MinInt64), in.ExecutedAt.Add(-24*time.Hour))
	r := Read(t.Context(), histstore.NewMonitored(p), in)
	if r.Problem != "" || r.Observation == nil || r.Observation.Target != nil ||
		!strings.Contains(r.Observation.TargetGap, "active minutes") ||
		r.Observation.Peers.Matched != 1 || r.Observation.Peers.Slowest == nil ||
		r.Observation.Peers.Slowest.QueryID != "17" {
		t.Fatalf("bursts became proof %+v", r)
	}
}

func TestExplicitExecutionWithMissingLink(t *testing.T) {
	st := histstore.NewMonitored(noRead{})
	in := request()
	in.ActionID = 0
	in.StepState = "failed"
	problem(t, 1, Read(t.Context(), st, in))
}
