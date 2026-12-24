package followup

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
)

func TestNoReceiptIsDifferentFromNoExecution(t *testing.T) {
	st := histstore.NewMonitored(noRead{})
	for _, state := range []string{"executed", "judging", "kept", "reverting", "reverted"} {
		r := Read(t.Context(), st, Request{StepState: state})
		problem(t, 1, r)
	}
	for _, state := range []string{"pending", "starting", "queued", "running", "awaiting_approval"} {
		if r := Read(t.Context(), st, Request{StepState: state}); r != nil {
			t.Fatalf("invented history %s %+v", state, r)
		}
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	r := Read(ctx, st, request())
	problem(t, 2, r)
	if !strings.Contains(r.Problem, "timed out") {
		t.Fatalf("lost deadline %+v", r)
	}
}

func TestRecoveryCannotIgnoreInterveningReset(t *testing.T) {
	p := db(t)
	in := request()
	rb := in.ExecutedAt.Add(30 * time.Minute)
	in.RolledBackAt, in.ActionOutcome = &rb, "rolled_back"
	seed(t, p, in, series{math.MinInt64, 2, 4, 4, 5}, series{7, 4, 2, 3, 8})
	// The target counters fell below the last observation, but remain well
	// above the pre-execution counters. This can happen after eviction.
	addWindow(t, p, rb, math.MinInt64, 2, 4, 5000)
	addWindow(t, p, rb, 7, 2, 2, 150000)
	addWindow(t, p, rb, 77, 2, 2, 150000)
	r := Read(t.Context(), histstore.NewMonitored(p), in)
	if r.Problem != "" || r.Observation == nil || r.Observation.State != "measured" ||
		r.Observation.Target.AfterMS != 5 || r.Observation.Peers.Observed != 1 {
		t.Fatalf("reversal at cut changed observation %+v", r)
	}
	w := r.Recovery
	if w == nil || w.State != "partial" || w.Target != nil || w.TargetGap == "" ||
		w.Peers.Observed != 2 || w.Peers.Matched != 1 || w.Peers.TimeChangeMS != -58 {
		t.Fatalf("eviction hidden or peers lost %+v", w)
	}
}

func TestRoleCannotSilentlyFilterAnObservation(t *testing.T) {
	p := db(t)
	in := request()
	seed(t, p, in, series{math.MinInt64, 2, 4, 4, 5}, series{7, 4, 2, 3, 8})
	ctx := t.Context()
	conn, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	_, err = conn.Exec(ctx, `GRANT USAGE ON SCHEMA sage TO pg_read_all_settings;
        GRANT SELECT ON sage.query_store TO pg_read_all_settings;
        ALTER TABLE sage.query_store ENABLE ROW LEVEL SECURITY;
        CREATE POLICY hide_peers ON sage.query_store USING(queryid<0);
        SET ROLE pg_read_all_settings`)
	if err != nil {
		t.Fatal(err)
	}
	r := Read(ctx, histstore.NewMonitored(conn.Conn()), in)
	if _, err = conn.Exec(ctx, `RESET ROLE`); err != nil {
		t.Fatal(err)
	}
	problem(t, 1, r)
	if !strings.Contains(r.Problem, "permission") {
		t.Fatalf("filtered peer set was not distinguished %+v", r)
	}
}

func TestNeverSerializeOverflow(t *testing.T) {
	p := db(t)
	in := request()
	seed(t, p, in, series{math.MinInt64, 2, 4, 4, 5}, series{7, 2, 2, 1, 5},
		series{8, 2, 2, 2, 4})
	change(t, p, `UPDATE sage.query_store SET total_exec_time=1e307
        WHERE queryid<0 AND captured_at=$1`, in.ExecutedAt.Add(29*time.Minute))
	r := Read(t.Context(), histstore.NewMonitored(p), in)
	w := r.Observation
	if r.Problem != "" || w == nil || w.Target != nil || !strings.Contains(w.TargetGap, "range") ||
		w.State != "partial" || w.Peers.Matched != 2 || w.Peers.Slowest == nil ||
		w.Peers.Slowest.QueryID != "7" {
		t.Fatalf("extreme counters %+v", r)
	}
	if doc, err := json.Marshal(r); err != nil || !strings.Contains(string(doc), `"matched":2`) {
		t.Fatalf("invalid wire format %s %v", doc, err)
	}
}
