package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/histstore"
)

// Pack calculations have no shared state. The live tools below exercise concurrent calls.
func TestMaintenanceDiagnosisPreservesIncarnationAndUnknown(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	w := workpack.Window{From: now.AddDate(0, 0, -30), To: now}
	h := &workpack.IndexHistory{First: w.From, Last: w.To, OID: 70, Epoch: "A", MaxGapSeconds: 3600}
	f := workpack.IndexFact{ID: "i", Index: "never", Valid: true, History: h, Scans: float64(0)}
	ix := workpack.Indexes{ScansStatus: "ok", Indexes: []workpack.IndexFact{f}}
	s := indexSignal(ix, w)
	if s.State != "needs_replica_evidence" || s.Values["locally_idle"] != 1 ||
		!strings.Contains(s.Next, "replica") || s.Evidence != "i" {
		t.Fatalf("unsafe review %+v", s)
	}
	for _, v := range []struct {
		scans  any
		status string
		days   int
		want   string
	}{
		{0, "reset", 30, "unknown"}, {0, "ok", 13, "unknown"}, {nil, "ok", 30, "unknown"},
		{0.9, "ok", 30, "unknown"}, {-1, "ok", 30, "unknown"}, {1, "ok", 30, "used"},
	} {
		ix.Indexes[0].Scans = v.scans
		ix.ScansStatus = v.status
		h.First = now.AddDate(0, 0, -v.days)
		got := indexSignal(ix, w)
		if got.State != v.want || got.Values["locally_idle"] != 0 {
			t.Fatalf("%+v -> %+v", v, got)
		}
	}
	h.First = w.From
	ix.Indexes[0].Scans = 0
	ix.Indexes[0].Unique = true
	if got := indexSignal(ix, w); got.State != "protected" {
		t.Fatalf("unique: %+v", got)
	}
}

func TestVacuumTrajectoryNeedsBoundedHistory(t *testing.T) {
	v := workpack.AutovacuumFact{ID: "a", Table: "t", LiveTuples: 100000}
	a, b, c := int64(1000), int64(18000), int64(41000)
	v.DeadTuples = []*int64{&a, &b, &c}
	days := []string{"2026-11-03", "2026-11-04", "2026-11-05"}
	date := func(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }
	sec := workpack.Autovacuum{Tables: []workpack.AutovacuumFact{v}, Days: days}
	if s := vacuumSignal(sec); s.State != "unknown" {
		t.Fatalf("no identity %+v", s)
	}
	sec.Tables[0].History = &workpack.TableHistory{First: date(3), Last: date(6), OID: 123}
	s := vacuumSignal(sec)
	if s.State != "rising" || s.Values["increase_rows"] != 40000 ||
		s.Values["last_dead_rows"] != 41000 ||
		s.Alternative == "" || s.Next == "" || s.Evidence != "a" {
		t.Fatalf("bad trend %+v", s)
	}
	sec.Tables[0].DeadTuples[1] = nil
	if s := vacuumSignal(sec); s.State != "unknown" {
		t.Fatalf("gap %+v", s)
	}
	sec.Tables[0].DeadTuples = []*int64{&c, &b, &a}
	if s := vacuumSignal(sec); s.State != "not_rising" {
		t.Fatalf("recovery %+v", s)
	}
	sec.Tables[0].History.First = date(5)
	if s := vacuumSignal(sec); s.State != "unknown" {
		t.Fatalf("recreated table %+v", s)
	}
}

func TestAdaptiveSignalToolsFailClosed(t *testing.T) {
	e := measuredEpisode(t)
	ctx := context.Background()
	read := e.probeTool()
	for _, bad := range []string{"", "null", "{}", `{"topic":"anything"}`,
		`{"topic":"vacuum","db":"other"}`, `{"topic":"vacuum","sql":"SELECT 1"}`,
		`{"topic":"locks","topic":"vacuum"}`, `{"topic":1}`} {
		if _, err := read(ctx, json.RawMessage(bad)); !errors.Is(err, agentloop.ErrInvalidArgs) {
			t.Fatalf("accepted %q: %v", bad, err)
		}
	}
	var wg sync.WaitGroup
	for _, topic := range []string{"vacuum", "locks", "index_usage", "regression"} {
		wg.Go(func() {
			out, err := read(ctx, json.RawMessage(`{"topic":"`+topic+`"}`))
			if err != nil || out.Evidence == nil || len(out.Evidence.Digest) != 64 ||
				!strings.Contains(out.Text, topic) || strings.Contains(out.Text, e.Database) {
				t.Errorf("bad evidence %s %+v %v", topic, out, err)
			}
		})
	}
	wg.Wait()
	var n int
	err := e.Pool.QueryRow(ctx, `SELECT count(*) FROM sage.review_stage_run WHERE run_id=$1
 AND stage LIKE 'probe_%'`, e.RunID).Scan(&n)
	if err != nil || n != 4 {
		t.Fatalf("receipts %d %v", n, err)
	}
	stale := *e
	stale.Revision++
	if _, err = stale.probeTool()(ctx, json.RawMessage(`{"topic":"locks"}`)); err == nil {
		t.Fatal("stale owner accessed catalog")
	}
}

func TestRegressionContrastKeepsPlanIdentityPrivate(t *testing.T) {
	c, _ := pilotDatabase(t)
	ctx := context.Background()
	_, err := c.Pool.Exec(ctx, `UPDATE sage.query_rollup_hourly SET rows=calls*2,
 plan_hash=CASE WHEN hour=date_trunc('hour',now())-interval '1 hour' THEN 'other'
 ELSE 'INJECTED_SECRET' END, temp_blks_written=3`)
	if err != nil {
		t.Fatal(err)
	}
	d, err := queryChange(ctx, histstore.Resolve(c.Pool))
	if err != nil || d.Contrast == nil || d.Contrast.Plan != "changed" ||
		d.Contrast.PriorRows != d.PriorCalls*2 ||
		d.Contrast.RecentTemp != 3 {
		t.Fatalf("lost operands %+v %v", d.Contrast, err)
	}
	raw, err := json.Marshal(d)
	if err != nil || strings.Contains(string(raw), "INJECTED_SECRET") {
		t.Fatalf("raw hash leaked %v", err)
	}
	_, err = c.Pool.Exec(ctx, `UPDATE sage.query_rollup_hourly SET plan_hash=NULL`)
	if err != nil {
		t.Fatal(err)
	}
	d, err = queryChange(ctx, histstore.Resolve(c.Pool))
	if err != nil || d.Contrast == nil || d.Contrast.Plan != "unknown" {
		t.Fatalf("invented plan %+v %v", d, err)
	}
}
