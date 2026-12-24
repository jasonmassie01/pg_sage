package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/histstore"
)

func vacuumPack(t *testing.T) (*episode, *workpack.Pack, vacuumHistory) {
	t.Helper()
	e := measuredEpisode(t)
	ctx := t.Context()
	_, err := e.Pool.Exec(ctx, `CREATE TABLE public.fresh_target(n integer)
        WITH(autovacuum_enabled=false, autovacuum_vacuum_threshold=9,
          autovacuum_vacuum_scale_factor=0.25);
        INSERT INTO public.fresh_target SELECT generate_series(1,100);
        CREATE TABLE public.other_target(n integer)`)
	if err != nil {
		t.Fatal(err)
	}
	var oid uint32
	err = e.Pool.QueryRow(ctx, `SELECT 'public.fresh_target'::regclass::oid`).Scan(&oid)
	if err != nil {
		t.Fatal(err)
	}
	end := time.Now().UTC().Truncate(24 * time.Hour)
	epoch := end.AddDate(0, 0, -10)
	for n := range 3 {
		when := end.AddDate(0, 0, n-3).Add(12 * time.Hour)
		_, err = e.Pool.Exec(ctx, `INSERT INTO sage.snapshots(collected_at,category,data) VALUES
            ($1,'system',jsonb_build_object('relation_stats_epoch',$2::timestamptz)),
            ($1,'tables',jsonb_build_array(jsonb_build_object('relid',$3::bigint,
                'schemaname','public','relname','fresh_target','n_live_tup',100,
                'n_dead_tup',$4::bigint)))`, when, epoch, oid, 20+n*40)
		if err != nil {
			t.Fatal(err)
		}
	}
	p, err := e.capturePack(ctx, end)
	if err != nil {
		t.Fatal(err)
	}
	return e, p, vacuumHistory{oid: oid, schema: "public", table: "fresh_target",
		last: end.Add(-12 * time.Hour), peak: 100, epoch: epoch}
}

func TestVacuumProofDiagnosticPreservesHistoricalRise(t *testing.T) {
	e, p, h := vacuumPack(t)
	ctx := t.Context()
	calls := e.Calls
	if err := e.diagnose(ctx, p); err != nil {
		t.Fatal(err)
	}
	var s Signal
	var stages int
	err := e.Pool.QueryRow(ctx, `SELECT output,count(*) OVER() FROM sage.review_stage_run
        WHERE run_id=$1 AND stage='vacuum_debt'`, e.RunID).Scan(&s, &stages)
	if err != nil || stages != 1 || s.State != "rising" ||
		s.Evidence != "table/av/public.fresh_target" ||
		s.Values["last_dead_rows"] != 100 || s.Values["increase_rows"] != 80 || e.Calls != calls-1 {
		t.Fatalf("historical evidence or budget %d %+v %v", e.Calls, s, err)
	}
	c := s.Current
	if c == nil || c.State != "changed_epoch" || c.DeadRows != nil || !c.HistoryAt.Equal(h.last) ||
		c.ObservedAt == nil || !c.ObservedAt.After(h.last) || !strings.Contains(s.Next, "reset") {
		t.Fatalf("a fresh database cannot settle 3-day history %+v %+v", c, s)
	}
	raw, err := json.Marshal(c)
	if err != nil || strings.Contains(string(raw), "fresh_target") ||
		strings.Contains(string(raw), e.Database) {
		t.Fatalf("disclosed local identifier %s %v", raw, err)
	}
}

func TestVacuumProofCatalogEffectiveOverridesAndRealVacuum(t *testing.T) {
	e, _, h := vacuumPack(t)
	ctx := t.Context()
	at := time.Now()
	if _, err := e.Pool.Exec(ctx, `VACUUM (ANALYZE) public.fresh_target`); err != nil {
		t.Fatal(err)
	}
	var row vacuumReading
	var err error
	for {
		row, err = e.readVacuum(ctx, h)
		if err != nil {
			t.Fatal(err)
		}
		if row.lastVacuum != nil || time.Since(at) > 5*time.Second {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !row.identity || !row.stats || row.epoch.IsZero() || row.dead != 0 || row.tuples != 100 ||
		row.base != 9 || row.scale != 0.25 || row.automatic || row.lastVacuum == nil ||
		row.active == nil || *row.active {
		t.Fatalf("wrong catalog reading %+v", row)
	}
	// Pair a synthetic earlier estimate to a genuine vacuum timestamp.
	// The full three-day fixture instead has a known mismatching epoch.
	h.epoch, h.last = row.epoch, row.lastVacuum.Add(-time.Millisecond)
	check := assessVacuum(h, row)
	if check.State != "resolved_since" || check.Threshold == nil || *check.Threshold != 34 ||
		check.LastVacuumAt == nil || !check.LastVacuumAt.Equal(*row.lastVacuum) {
		t.Fatalf("missing genuine vacuum %+v", check)
	}
	_, err = e.Pool.Exec(ctx, `ALTER TABLE public.fresh_target RENAME TO old_target;
        CREATE TABLE public.fresh_target(n integer)`)
	if err != nil {
		t.Fatal(err)
	}
	row, err = e.readVacuum(ctx, h)
	if err != nil || row.identity || assessVacuum(h, row).State != "changed_identity" {
		t.Fatalf("same name reused old history %+v %v", row, err)
	}
}

func TestVacuumProofConsentScopeAndBudget(t *testing.T) {
	e, p, h := vacuumPack(t)
	ctx := t.Context()
	var av workpack.Autovacuum
	if err := json.Unmarshal(p.File("autovacuum.json"), &av); err != nil {
		t.Fatal(err)
	}
	initial := e.Calls
	for _, why := range []string{"exhausted", "restored", "unbound", "other database", "no rise"} {
		checkVacuumSkip(t, e, p, av, why)
		e.Calls = initial
	}
	var remaining int
	err := e.Pool.QueryRow(ctx, `SELECT remaining_calls FROM sage.review_investigation
        WHERE run_id=$1`, e.RunID).Scan(&remaining)
	if err != nil || remaining != initial {
		t.Fatalf("wasted calls %d/%d %v", remaining, initial, err)
	}
	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	_, err = e.readVacuum(ctx2, h)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation %v", err)
	}
	_, err = e.Pool.Exec(ctx, `UPDATE sage.review_investigation SET reviewer_oid=0 WHERE run_id=$1`,
		e.RunID)
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.readVacuum(ctx, h)
	if err == nil || r.identity {
		t.Fatalf("role change was ignored %+v %v", r, err)
	}
}

func checkVacuumSkip(t *testing.T, e *episode, p *workpack.Pack,
	av workpack.Autovacuum, why string) {
	t.Helper()
	s := vacuumSignal(av)
	switch why {
	case "exhausted":
		e.Calls = 4
	case "restored":
		var err error
		p, err = workpack.Decode(p.Body, p.Manifest)
		if err != nil {
			t.Fatal(err)
		}
	case "unbound":
		store, err := histstore.NewMeta(e.Pool, 51)
		if err != nil {
			t.Fatal(err)
		}
		defer histstore.Register(e.Pool, e.Database, store)()
	case "other database":
		clone := *p
		clone.Manifest.Database = "PRIVATE"
		p = &clone
	case "no rise":
		s.State = "not_rising"
	}
	prior := e.Calls
	err := e.checkVacuum(t.Context(), p, av, &s)
	if err != nil || e.Calls != prior {
		t.Fatalf("unnecessary read %s %+v %v", why, s, err)
	}
	if why == "no rise" {
		if s.Current != nil {
			t.Fatalf("invented check %+v", s)
		}
	} else if s.Current == nil || s.Current.State != "unknown" || s.Current.Detail == "" {
		t.Fatalf("unchecked %s %+v", why, s)
	}
}

func TestVacuumProofConcurrentUnrelatedTable(t *testing.T) {
	e, _, h := vacuumPack(t)
	var wg sync.WaitGroup
	for n := range 5 {
		v := h
		if n%2 == 1 {
			v.table = "other_target"
		}
		wg.Go(func() {
			row, err := e.readVacuum(t.Context(), v)
			if err != nil || row.identity != (n%2 == 0) {
				t.Errorf("wrong identity %d %+v %v", n, row, err)
			}
		})
	}
	wg.Wait()
}
