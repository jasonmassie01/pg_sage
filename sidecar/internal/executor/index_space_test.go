package executor

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/policy"
)

func TestIndexSpaceReservesBothMargins(t *testing.T) {
	now := time.Unix(1234567, 0)
	const gb = 1 << 30
	for _, tc := range []struct {
		size        int64
		free, total float64
		age         time.Duration
		want        permission.Space
	}{
		{gb, 3 * gb, 10 * gb, 15 * time.Minute, permission.SpaceEnough},
		{gb, 3*gb - 1, 10 * gb, 0, permission.SpaceShort},
		{gb, 3 * gb, 10*gb + 1, 0, permission.SpaceShort},
		{gb, 0, 10 * gb, 0, permission.SpaceShort},
		{-1, 0, 10 * gb, 0, permission.SpaceUnknown},
		{gb, 0, 10 * gb, 15*time.Minute + 1, permission.SpaceUnknown},
		{gb, 0, 10 * gb, -time.Second, permission.SpaceUnknown},
		{gb, math.NaN(), 10 * gb, 0, permission.SpaceUnknown},
		{gb, gb, 0, 0, permission.SpaceUnknown},
		{gb, 11 * gb, 10 * gb, 0, permission.SpaceUnknown},
		{gb, gb, math.Inf(1), 0, permission.SpaceUnknown},
	} {
		got := storageState(tc.size, tc.free, tc.total, now.Add(-tc.age), now)
		if got != tc.want {
			t.Errorf("%+v got %q", tc, got)
		}
	}
}

type indexDisk struct {
	free float64
	err  error
}

func (d indexDisk) FreeStorage(context.Context) (float64, float64, time.Time, error) {
	return d.free, 10 << 30, time.Now(), d.err
}

func TestIndexSpaceDoesNotTrustRequestEvidence(t *testing.T) {
	e := New(nil, config.DefaultConfig(), time.Time{}, func(string, string, ...any) {})
	e.SetStorage(indexDisk{free: 4 << 30})
	req := policy.ActionRequest{Contract: &policy.ActionContract{ActionType: "create_index_concurrently"},
		SQL:      "CREATE INDEX CONCURRENTLY odds ON public.orders (lower(city))",
		Evidence: map[string]any{"storage_bytes": 1, "index_space": "enough", "size_bytes": 1}}
	got := e.indexSpace(context.Background(), req)
	if got == nil || got.Bytes != -1 || got.State != permission.SpaceUnknown {
		t.Fatalf("trusted request estimate %+v", got)
	}
	stampBudgetEvidence(req.Evidence, req, policy.Decision{})
	if _, ok := req.Evidence["storage_bytes"]; ok {
		t.Fatal("spent caller-supplied storage")
	}
	if _, ok := req.Evidence["index_space"]; ok {
		t.Fatal("trusted caller-supplied headroom")
	}
	if got := e.indexSpace(context.Background(), policy.ActionRequest{}); got != nil {
		t.Fatalf("charged empty request %+v", got)
	}
}

func TestIndexSpaceCatalogEstimateAndLedger(t *testing.T) {
	pool, ctx := isolatedSageDB(t)
	e := New(pool, config.DefaultConfig(), time.Time{}, func(string, string, ...any) {})
	req := policy.ActionRequest{Contract: &policy.ActionContract{ActionType: "create_index_concurrently"},
		SQL: "CREATE INDEX CONCURRENTLY odds ON public.orders (i) INCLUDE (j) WHERE i<0"}
	if _, err := pool.Exec(ctx, `CREATE TABLE public.orders AS
  SELECT i,i::bigint AS j FROM generate_series(1,900) AS x(i)`); err != nil {
		t.Fatal(err)
	}
	if got := e.indexSpace(ctx, req); got == nil || got.Bytes != -1 {
		t.Fatalf("unmeasured %+v", got)
	}
	if _, err := pool.Exec(ctx, "ANALYZE public.orders"); err != nil {
		t.Fatal(err)
	}
	e.SetStorage(indexDisk{free: 4 << 30, err: errors.New("sample unavailable")})
	if got := e.indexSpace(ctx, req); got.Bytes != 28000 || got.State != permission.SpaceUnknown {
		t.Fatalf("missing telemetry %+v", got)
	}
	e.SetStorage(indexDisk{free: 1 << 30})
	got := e.indexSpace(ctx, req)
	if got.Bytes != 28000 || got.State != permission.SpaceShort {
		t.Fatalf("catalog %+v", got)
	}
	evidence := map[string]any{"storage_bytes": int64(1)}
	stampBudgetEvidence(evidence, req, policy.Decision{IndexSpace: got})
	if evidence["storage_bytes"] != int64(28000) {
		t.Fatalf("charge = %v", evidence)
	}
	ids := spendKind(t, pool, ctx, "performance", 0, "public.orders")
	if _, err := pool.Exec(ctx, `UPDATE sage.decision SET evidence=evidence||'{"storage_bytes":28000,"index_space":{"source":"catalog"}}'
 WHERE id=(SELECT decision_id FROM sage.action_log WHERE id=$1)`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if usage := hygieneUsage(t, e, ctx, "public.orders_old"); usage.StorageBytes != 28000 {
		t.Fatalf("window forgot index space %+v", usage)
	}
}
