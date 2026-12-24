package followup

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestMain(m *testing.M) {
	os.Exit(testdb.RunBootstrapped(m.Run, "internal/review/followup", schema.Bootstrap))
}

func db(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(t.Context(), testdb.CreateBootstrappedDatabase(t, "followup"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	if err := schema.Bootstrap(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

type series struct {
	id                    int64
	priorRate, recentRate int
	priorMS, recentMS     float64
}

// The large jump at each cut must never be counted as work during either
// window. The collector stores cumulative counters. The means are decoys.
func addWindow(t *testing.T, p *pgxpool.Pool, from time.Time, id int64,
	rate int, ms float64, base int) {
	t.Helper()
	tag, err := p.Exec(t.Context(), `INSERT INTO sage.query_store(captured_at,queryid,calls,
 total_exec_time,mean_exec_time,stats_epoch,plan_hash)
 SELECT $1::timestamptz+i*interval '1 minute',$2,$3::bigint+i*$4::bigint,
  $3::bigint*100+(i*$4::bigint)*$5::float8,987654,$6::timestamptz,'PRIVATE:SQL'
 FROM generate_series(0,29) AS i`, from, id, base, rate, ms,
		request().ExecutedAt.Add(-24*time.Hour))
	if err != nil || tag.RowsAffected() != 30 {
		t.Fatal("seeding counters", tag, err)
	}
}

func seed(t *testing.T, p *pgxpool.Pool, in Request, work ...series) {
	t.Helper()
	for _, s := range work {
		if s.priorRate > 0 {
			addWindow(t, p, in.ExecutedAt.Add(-30*time.Minute), s.id, s.priorRate, s.priorMS, 1)
		}
		if s.recentRate > 0 {
			addWindow(t, p, *in.ExecutedAt, s.id, s.recentRate, s.recentMS, 100000)
		}
	}
}

func TestMeasuredWindowPreservesMixAndTime(t *testing.T) {
	p := db(t)
	in := request()
	seed(t, p, in,
		series{math.MinInt64, 2, 4, 5, 3}, series{1, 2, 4, 1, 4},
		series{-9, 2, 10, 100, 70}, series{11, 2, 15, 2, 4}, series{22, 2, 4, 4, 4})
	in.Now = in.ExecutedAt.Add(30 * time.Minute)
	r := Read(t.Context(), histstore.NewMonitored(p), in)
	if r == nil || r.Problem != "" || r.Recovery != nil || r.Observation == nil {
		t.Fatalf("receipt %+v", r)
	}
	w := r.Observation
	if w.State != "measured" || w.Detail == "" || w.From.Location() != time.UTC ||
		!w.From.Equal(*in.ExecutedAt) || !w.BaselineTo.Equal(w.From) || !w.To.Equal(in.Now) ||
		w.BaselineTo.Sub(w.BaselineFrom) != 30*time.Minute || w.TargetGap != "" {
		t.Fatalf("wrong measurement window %+v", w)
	}
	s := w.Target
	if s == nil || s.BeforeMS != 5 || s.AfterMS != 3 || s.ChangePct == nil ||
		math.Abs(*s.ChangePct+40) > 1e-8 || s.BeforeCalls != "58" || s.AfterCalls != "116" ||
		s.BeforeSamples != 29 || s.AfterSamples != 29 {
		t.Fatalf("target %+v", s)
	}
	peers := w.Peers
	if peers == nil || peers.Observed != 4 || peers.Matched != 4 || peers.Slower != 2 ||
		peers.TimeChangeMS != -7482 || peers.SlowerMS != 1218 {
		t.Fatalf("workload mix concealed a slowdown %+v", peers)
	}
	worst := peers.Slowest
	if worst == nil || worst.QueryID != "11" || worst.BeforeMS != 2 || worst.AfterMS != 4 ||
		worst.TimeChangeMS != 870 || worst.BeforeCalls != "58" || worst.AfterCalls != "435" {
		t.Fatalf("wrong doubled peer %+v", worst)
	}
	raw, err := json.Marshal(r)
	if err != nil || strings.Contains(string(raw), "PRIVATE") ||
		strings.Contains(string(raw), "987654") ||
		!strings.Contains(string(raw), `"query_id":"-9223372036854775808"`) ||
		!strings.Contains(string(raw), `"action_id":"9223372036854775807"`) ||
		!strings.Contains(string(raw), `"change_pct":-40`) {
		t.Fatalf("wrong wire representation %s %v", raw, err)
	}
}

func TestAfterReversalRequiresItsOwnTime(t *testing.T) {
	p := db(t)
	in := request()
	st := histstore.NewMonitored(p)
	later := in.ExecutedAt.Add(45 * time.Minute)
	in.RolledBackAt = &later
	in.ActionOutcome = "rolled_back"
	seed(t, p, in, series{math.MinInt64, 2, 4, 3, 9}, series{-5, 2, 4, 4, 7})
	r := Read(t.Context(), st, in)
	if r.Problem != "" || r.Observation.State != "measured" || r.Observation.Target.AfterMS != 9 ||
		r.Recovery == nil || r.Recovery.State != "waiting" || r.Recovery.Target != nil {
		t.Fatalf("reused original watch %+v", r)
	}
	addWindow(t, p, later, math.MinInt64, 5, 3, 200000)
	addWindow(t, p, later, -5, 2, 4, 200000)
	in.Now = later.Add(30 * time.Minute)
	for _, state := range []string{"kept", "failed", "judging", "executed", "reverted"} {
		in.StepState = state
		r = Read(t.Context(), st, in)
		if r.Problem != "" || r.Recovery == nil || r.Observation.Target.AfterMS != 9 ||
			r.Observation.Peers.Slowest != nil || r.Observation.Peers.Slower != 1 {
			t.Fatalf("lost original state %s %+v", state, r)
		}
		w := r.Recovery
		if w.State != "measured" || !w.From.Equal(later) || !w.BaselineTo.Equal(*in.ExecutedAt) ||
			w.Target.BeforeMS != 3 || w.Target.AfterMS != 3 || w.Target.ChangePct == nil ||
			*w.Target.ChangePct != 0 || w.Peers.Slower != 0 || w.Peers.Matched != 1 {
			t.Fatalf("wrong recovery comparison %+v", w)
		}
	}
}

func TestEarlyRollbackSkipsContaminatedObservation(t *testing.T) {
	p := db(t)
	in := request()
	at := in.ExecutedAt.Add(5 * time.Minute)
	in.RolledBackAt, in.ActionOutcome, in.StepState = &at, "reverted", "reverted"
	addWindow(t, p, in.ExecutedAt.Add(-30*time.Minute), math.MinInt64, 2, 2, 1)
	addWindow(t, p, at, math.MinInt64, 2, 1, 3000)
	r := Read(t.Context(), histstore.NewMonitored(p), in)
	if r.Problem != "" || r.Observation.State != "unavailable" || r.Observation.Target != nil ||
		r.Observation.Peers != nil || r.Recovery == nil || r.Recovery.State != "partial" ||
		r.Recovery.Target.BeforeMS != 2 || r.Recovery.Target.AfterMS != 1 ||
		r.Recovery.Peers.Matched != 0 {
		t.Fatalf("confused execution with recovery %+v", r)
	}
}

func TestScopedAndConcurrentOverlappingIDs(t *testing.T) {
	p := db(t)
	ctx := t.Context()
	in := request()
	if err := schema.BootstrapHistoryStore(ctx, p); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{71, 72, 0} {
		seed(t, p, in, series{math.MinInt64, 2, 4, 3, float64(1 + id)}, series{84, 2, 4, 2, 4})
		if id == 0 {
			continue
		}
		_, err := p.Exec(ctx, `UPDATE sage.query_store SET database_id=$1 WHERE database_id IS NULL`, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	self, err := histstore.OpenMonitored(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	m71, err := histstore.NewMeta(p, 71)
	if err != nil {
		t.Fatal(err)
	}
	m72, err := histstore.NewMeta(p, 72)
	if err != nil {
		t.Fatal(err)
	}
	stores := map[int]histstore.Store{0: histstore.NewMonitored(p), -1: self, 71: m71, 72: m72}
	var wg sync.WaitGroup
	for id, st := range stores {
		req := in
		req.HistoryID = id
		wg.Go(func() {
			r := Read(ctx, st, req)
			if r.Problem != "" || r.Observation == nil || r.Observation.State != "measured" ||
				r.Observation.Target.AfterMS != float64(1+max(0, id)) ||
				r.Observation.Peers.Matched != 1 {
				t.Errorf("wrong scope %d %+v", id, r)
			}
		})
	}
	wg.Wait()
	in.HistoryID = 71
	problem(t, 1, Read(ctx, m72, in))
	problem(t, 2, Read(ctx, self, in))
	in.HistoryID = 0
	problem(t, 3, Read(ctx, self, in))
}
