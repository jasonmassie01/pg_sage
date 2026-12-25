package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/histstore"
)

type impactPair struct {
	scope       int
	id          int64
	priorCalls  int64
	priorMS     float64
	recentCalls int64
	recentMS    float64
}

// Rollups already contain totals. Keep the same query in distinct row scopes
// to exercise the actual joins and not a Go copy of the selection algorithm.
func seedImpact(t *testing.T, c *Coordinator, pairs ...impactPair) {
	t.Helper()
	for _, pair := range pairs {
		_, err := c.Pool.Exec(t.Context(), `INSERT INTO sage.query_rollup_hourly
 (database_id,queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,
  temp_blks_read,temp_blks_written,epoch_break,pairs,plan_hash)
 SELECT NULLIF($1::integer,0),$2,date_trunc('hour',now(),'UTC')-i*interval '1h',
  CASE i WHEN 2 THEN $3::bigint ELSE $5::bigint END,
  CASE i WHEN 2 THEN $4::float8 ELSE $6::float8 END,
  50*i,0,2*i,0,0,false,2,'private-'||i
 FROM generate_series(1,2) i`, pair.scope, pair.id, pair.priorCalls, pair.priorMS,
			pair.recentCalls, pair.recentMS)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestImpactLargestAddedTimeAtCurrentVolume(t *testing.T) {
	c, _ := fixture(t)
	seedImpact(t, c,
		impactPair{0, 1, 10, 1, 10, 11},              // 11x, +10 ms.
		impactPair{0, -7, 30000, 60000, 6000, 24000}, // 2x, +12,000 ms.
		impactPair{0, 3, 10, 10, 20000, 30000},       // 1.5x, large total increase.
		impactPair{0, 4, 10, 30, 5000, 26000},        // 1.733x, raw total above leader.
	)
	d, err := queryChange(t.Context(), histstore.NewMonitored(c.Pool))
	if err != nil || d.RecentExecMS == nil {
		t.Fatalf("comparison missing %+v: %v", d, err)
	}
	added := *d.RecentExecMS - float64(d.Calls)*(d.PriorExecMS/float64(d.PriorCalls))
	t.Logf("selected %s at %.5fx, %d recent calls, %g ms added", d.QueryID, d.Ratio, d.Calls, added)
	if d.QueryID != "-7" || d.PriorCalls != 30000 || d.Calls != 6000 || d.PriorExecMS != 60000 ||
		*d.RecentExecMS != 24000 || d.Ratio != 2 || added != 12000 {
		t.Fatalf("wrong impact leader %+v", d)
	}
	if d.Contrast == nil || d.Contrast.Plan != "changed" || d.Contrast.PriorRows != 100 ||
		d.Contrast.RecentRows != 50 || d.To == nil || d.From == nil || d.To.Sub(*d.From) != 2*time.Hour {
		t.Fatalf("evidence does not match winning pair %+v", d)
	}
	raw, err := json.Marshal(d)
	if err != nil || strings.Contains(string(raw), "private-") {
		t.Fatal("raw plan disclosed", err)
	}
}

func TestImpactThresholdAndSignedTies(t *testing.T) {
	c, _ := fixture(t)
	const low = math.MinInt64
	seedImpact(t, c,
		impactPair{0, 1, 10, 10, 100000, 199999.9999}, // larger absolute shift but under 2x.
		impactPair{0, low, 10, 5, 10, 15},             // 3x, +10 ms.
		impactPair{0, math.MaxInt64, 10, 5, 10, 15},   // 3x, same impact.
		impactPair{0, 2, 10, 10, 10, 20},              // 2x, same impact.
	)
	for range 3 {
		d, err := queryChange(t.Context(), histstore.NewMonitored(c.Pool))
		if err != nil || d.QueryID != "-9223372036854775808" || d.Ratio != 3 {
			t.Fatalf("unstable signed tie %+v %v", d, err)
		}
	}
	_, err := c.Pool.Exec(t.Context(), `DELETE FROM sage.query_rollup_hourly WHERE queryid=$1
 OR queryid=$2`, int64(low), int64(math.MaxInt64))
	if err != nil {
		t.Fatal(err)
	}
	d, err := queryChange(t.Context(), histstore.NewMonitored(c.Pool))
	if err != nil || d.QueryID != "2" || d.Ratio != 2 {
		t.Fatalf("subthreshold pair overtook regression %+v %v", d, err)
	}
}

func TestImpactFallbackPreservesComparableEvidence(t *testing.T) {
	c, _ := fixture(t)
	st := histstore.NewMonitored(c.Pool)
	seedImpact(t, c,
		impactPair{0, -2, 10, 10, 20, 39.99},
		impactPair{0, 5, 1000, 10000, 500000, 8000000},
		impactPair{0, 6, 10, 10, 10, 0},
		impactPair{0, 7, 10, 0, 10, 10000},
	)
	d, err := queryChange(t.Context(), st)
	if err != nil || d.QueryID != "-2" || d.Ratio >= 2 || d.Ratio <= 1.999 {
		t.Fatalf("largest valid subthreshold ratio lost %+v %v", d, err)
	}
	if _, err = c.Pool.Exec(t.Context(), `UPDATE sage.query_rollup_hourly SET epoch_break=true
 WHERE queryid IN (-2,5)`); err != nil {
		t.Fatal(err)
	}
	d, err = queryChange(t.Context(), st)
	if err != nil || d.QueryID != "6" || d.Ratio != 0 ||
		d.RecentExecMS == nil || *d.RecentExecMS != 0 {
		t.Fatalf("measured zero lost %+v %v", d, err)
	}
	if _, err = c.Pool.Exec(t.Context(), `UPDATE sage.query_rollup_hourly SET pairs=0
 WHERE queryid=6`); err != nil {
		t.Fatal(err)
	}
	d, err = queryChange(t.Context(), st)
	if !errors.Is(err, pgx.ErrNoRows) || d.To == nil || d.From != nil || d.QueryID != "" {
		t.Fatalf("lost single-hour progress %+v %v", d, err)
	}
}

func TestImpactIgnoresInvalidPairsAndExtremes(t *testing.T) {
	c, _ := fixture(t)
	st := histstore.NewMonitored(c.Pool)
	seedImpact(t, c,
		impactPair{0, 1, 10, 10, 10, 20},
		impactPair{0, 0, 10, 1, 10, 100000},
		impactPair{0, 2, 9, 1, 10, 100000},
		impactPair{0, 3, 10, 1, 9, 100000},
		impactPair{0, 4, 10, 0, 10, 100000},
		impactPair{0, 5, 10, 1, 10, math.NaN()},
		impactPair{0, 6, 10, 1, 10, math.Inf(1)},
		impactPair{0, 7, 10, math.Inf(1), 10, 100000},
		impactPair{0, 8, 10, math.NaN(), 10, 100000},
		impactPair{0, 9, 0, 1, 10, 100000},
		impactPair{0, 10, 10, 1, 0, 100000},
		impactPair{0, 11, 10, 1, 10, 100000},
		impactPair{0, 12, 10, 1, 10, 100000},
	)
	_, err := c.Pool.Exec(t.Context(), `UPDATE sage.query_rollup_hourly
 SET epoch_break=queryid=11,pairs=CASE WHEN queryid=12 THEN 0 ELSE 2 END
 WHERE queryid IN (11,12) AND hour=date_trunc('hour',now(),'UTC')-interval '2 hours'`)
	if err != nil {
		t.Fatal(err)
	}
	d, err := queryChange(t.Context(), st)
	if err != nil || d.QueryID != "1" || d.Calls != 10 || d.PriorCalls != 10 || d.Ratio != 2 {
		t.Fatalf("invalid evidence survived %+v %v", d, err)
	}
}

func TestImpactConcurrentMemberAndLocalIsolation(t *testing.T) {
	c, _ := fixture(t)
	seedImpact(t, c,
		impactPair{0, -4, 10, 100, 10, 200},
		impactPair{71, -4, 10, 1, 10, 8},
		impactPair{72, -4, 10, 2, 10, 20000},
		impactPair{73, 2, 10, 1, 10, 100000},
	)
	var wg sync.WaitGroup
	for _, scope := range []struct {
		db    int
		ratio float64
	}{{0, 2}, {71, 8}, {72, 10000}} {
		st := histstore.NewMonitored(c.Pool)
		if scope.db != 0 {
			var err error
			st, err = histstore.NewMeta(c.Pool, scope.db)
			if err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			wg.Go(func() {
				d, err := queryChange(t.Context(), st)
				if err != nil || d.QueryID != "-4" || d.Ratio != scope.ratio {
					t.Errorf("scope %d selected %s ratio %.1f: %v", scope.db, d.QueryID, d.Ratio, err)
				}
			})
		}
	}
	wg.Wait()
}

func TestImpactRefusesAbsentOrCancelledReads(t *testing.T) {
	c, _ := fixture(t)
	st := histstore.NewMonitored(c.Pool)
	d, err := queryChange(t.Context(), st)
	if !errors.Is(err, pgx.ErrNoRows) || d.To != nil || d.QueryID != "" {
		t.Fatalf("empty history became evidence %+v %v", d, err)
	}
	if _, err = queryChange(t.Context(), histstore.Store{}); !errors.Is(err, histstore.ErrNoDatabase) {
		t.Fatalf("missing history handle: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d, err = queryChange(ctx, st); !errors.Is(err, context.Canceled) || d.QueryID != "" {
		t.Fatalf("cancelled read returned %+v %v", d, err)
	}
}
