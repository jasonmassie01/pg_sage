package agentguard

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Sever only this test's client socket, after PostgreSQL restored the roles
// and stored their action but before the separate control update is sent.
type dropReleaseConnection struct {
	dropped atomic.Bool
	result  chan error
}

func (d *dropReleaseConnection) TraceQueryStart(ctx context.Context, conn *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "guard_unfreeze") &&
		strings.Contains(data.SQL, "UPDATE sage.guard_freezes") &&
		d.dropped.CompareAndSwap(false, true) {
		d.result <- conn.PgConn().Conn().Close()
	}
	return ctx
}

func (*dropReleaseConnection) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestUnfreeze_InterruptedControlSocketRecontainsThenNeedsFreshReview(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	trace := &dropReleaseConnection{result: make(chan error, 1)}
	cfg := f.super.Config()
	cfg.ConnConfig.Tracer = trace
	control, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(control.Close)
	f.store = NewStore(control)
	f.rebuild(t)
	result, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, f.newAdmin(t), "approve"))
	require.True(t, trace.dropped.Load())
	require.NoError(t, <-trace.result)
	require.ErrorContains(t, err, "unresolved")
	require.False(t, result.Applied || result.Pending)
	require.True(t, result.Unresolved)
	require.True(t, result.Recontained)
	require.Equal(t, first.RequestID, result.RequestID)
	require.Len(t, result.Clusters, 1)
	require.True(t, result.Clusters[0].Rotated)
	require.Positive(t, result.Clusters[0].ActionID)
	requireRecontained(t, f, p, first)
}
