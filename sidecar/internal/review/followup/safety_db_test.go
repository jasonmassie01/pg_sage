package followup

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/histstore"
)

func change(t *testing.T, p *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	tag, err := p.Exec(t.Context(), sql, args...)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatal("invalid fixture", tag, err)
	}
}

func TestSparseOrUnsafeIDsDoNotCancelIndependentEvidence(t *testing.T) {
	p := db(t)
	in := request()
	st := histstore.NewMonitored(p)
	empty := Read(t.Context(), st, in)
	if empty.Problem != "" || empty.Observation == nil || empty.Observation.State != "unavailable" ||
		empty.Observation.Target != nil || empty.Observation.TargetGap == "" ||
		empty.Observation.Peers == nil || empty.Observation.Peers.Observed != 0 {
		t.Fatalf("empty store %+v", empty)
	}
	seed(t, p, in, series{math.MinInt64, 2, 4, 0, 5}, series{-8, 2, 4, 5, 6},
		series{1, 0, 2, 2, 4}, series{2, 2, 0, 2, 4}, series{0, 2, 2, 2, 4})
	for i := 3; i <= 14; i++ {
		seed(t, p, in, series{int64(i), 2, 4, 2, 4})
	}
	damage(t, p, *in.ExecutedAt)
	r := Read(t.Context(), st, in)
	if r.Problem != "" || r.Observation == nil || r.Observation.Target == nil ||
		r.Observation.Target.ChangePct != nil || r.Observation.Target.AfterMS != 5 {
		t.Fatalf("unexpected zero baseline handling %+v", r)
	}
	for i := 1; i <= 14; i++ {
		in.QueryID = strconv.Itoa(i)
		r = Read(t.Context(), st, in)
		if r.Problem != "" || r.Observation == nil {
			t.Fatalf("id %d lost window %+v", i, r)
		}
		w := r.Observation
		if w.State != "partial" || w.Target != nil || w.TargetGap == "" || w.Peers == nil ||
			w.Peers.Observed != 15 || w.Peers.Matched != 2 || w.Peers.Slowest != nil {
			t.Fatalf("unsafe id %d became evidence %+v peers %+v", i, w, w.Peers)
		}
		if doc, err := json.Marshal(r); err != nil || strings.Contains(string(doc), "PRIVATE") {
			t.Fatalf("unsafe value in report %s %v", doc, err)
		}
	}
}

func damage(t *testing.T, p *pgxpool.Pool, at time.Time) {
	t.Helper()
	change(t, p, `UPDATE sage.query_store SET stats_epoch=NULL WHERE queryid=3`)
	change(t, p, `UPDATE sage.query_store SET stats_epoch=$1 WHERE queryid=4 AND captured_at>=$1`, at)
	change(t, p, `UPDATE sage.query_store SET stats_epoch=captured_at+interval '1 second'
        WHERE queryid=5 AND captured_at=$1`, at)
	change(t, p, `UPDATE sage.query_store SET calls=1 WHERE queryid=6 AND captured_at=$1`,
		at.Add(6*time.Minute))
	change(t, p, `UPDATE sage.query_store SET total_exec_time='NaN' WHERE queryid=7`)
	change(t, p, `UPDATE sage.query_store SET total_exec_time='Infinity' WHERE queryid=8`)
	change(t, p, `UPDATE sage.query_store SET captured_at=$1 WHERE queryid=9
        AND captured_at=$1::timestamptz+interval '1 minute'`, at)
	change(t, p, `DELETE FROM sage.query_store WHERE queryid=10
        AND captured_at BETWEEN $1::timestamptz+interval '10 minutes'
        AND $1::timestamptz+interval '12 minutes'`, at)
	change(t, p, `DELETE FROM sage.query_store WHERE queryid=11 AND captured_at>=$1
        AND captured_at<$1::timestamptz+interval '3 minutes'`, at)
	change(t, p, `DELETE FROM sage.query_store WHERE queryid=12 AND captured_at>=$1`,
		at.Add(28*time.Minute))
	change(t, p, `UPDATE sage.query_store SET calls=calls-100000 WHERE queryid=13
        AND captured_at>=$1`, at)
	change(t, p, `UPDATE sage.query_store SET calls=calls-4 WHERE queryid=14
        AND captured_at=$1`, at.Add(15*time.Minute))
}

func TestFloorsRequireIndependentActiveMinutesAndCalls(t *testing.T) {
	p := db(t)
	in := request()
	in.Now = in.ExecutedAt.Add(7*24*time.Hour - 30*time.Minute)
	// 15 intervals exactly, 30 calls, final sample exactly 28 minutes.
	for _, n := range []int{-1, 0} {
		start := in.ExecutedAt.Add(time.Duration(n) * 30 * time.Minute)
		change(t, p, `INSERT INTO sage.query_store(captured_at,queryid,calls,
            total_exec_time,mean_exec_time,stats_epoch)
            SELECT $1::timestamptz+i*interval '112 seconds',id,
              $2::int+i*2-((i=15 AND id=2)::integer),$2::int+i*4,1,$3::timestamptz
            FROM generate_series(0,15) i,generate_series(1,3) id`, start, (n+1)*1000,
			in.ExecutedAt.Add(-time.Hour))
	}
	// Keep all 15 sample rows after the anchor and the same total calls,
	// but make one observed interval idle in both counters.
	change(t, p, `UPDATE sage.query_store SET calls=calls-2,total_exec_time=total_exec_time-4
        WHERE queryid=3 AND captured_at=$1`, in.ExecutedAt.Add(112*time.Second))
	in.QueryID = "1"
	w := Read(t.Context(), histstore.NewMonitored(p), in).Observation
	if w == nil || w.State != "partial" || w.Target == nil || w.Target.AfterSamples != 15 ||
		w.Target.BeforeSamples != 15 || w.Target.BeforeCalls != "30" || w.Target.AfterCalls != "30" ||
		w.Target.BeforeMS != 2 || w.Peers.Observed != 2 || w.Peers.Matched != 0 {
		t.Fatalf("wrong floor %+v", w)
	}
}

func TestSignedTieAndLowerThreshold(t *testing.T) {
	p := db(t)
	in := request()
	seed(t, p, in, series{math.MinInt64, 2, 4, 3, 4}, series{3, 2, 4, 1, 3},
		series{-4, 2, 4, 1, 3}, series{-10, 2, 4, 2, 4}, series{-20, 2, 40, 30, 59.9})
	for _, outcome := range []string{"monitoring", "success", "verification_expired"} {
		in.ActionOutcome = outcome
		r := Read(t.Context(), histstore.NewMonitored(p), in)
		if r.Problem != "" || r.Observation == nil || r.Observation.State != "measured" ||
			r.Observation.Peers.Slower != 4 || r.Observation.Peers.Slowest == nil ||
			r.Observation.Peers.Slowest.QueryID != "-4" {
			t.Fatalf("unstable ranked peer %+v", r)
		}
	}
}
