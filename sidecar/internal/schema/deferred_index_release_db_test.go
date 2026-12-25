package schema

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Observe the last instant before PostgreSQL can see Terminate. Simply
// retrying after Close races the server's asynchronous session cleanup.
type buildTerminateWriter struct {
	io.Writer
	before func()
}

func (w buildTerminateWriter) Write(p []byte) (int, error) {
	if bytes.Equal(p, []byte{'X', 0, 0, 0, 4}) {
		w.before()
	}
	return w.Writer.Write(p)
}

const unrelatedBuildLock = "unrelated test session lock"

type buildLockProbe struct {
	builderFree, unrelatedFree bool
	err                        error
}

// A distinct session tries the exact keys. Transaction-scoped probes expire
// with the statement so the observer never keeps either lock.
func probeBuildLocks(ctx context.Context, observer *pgxpool.Pool) buildLockProbe {
	var p buildLockProbe
	p.err = observer.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1)),
		pg_try_advisory_xact_lock(hashtext($2))`, deferredBuildLockKey, unrelatedBuildLock).
		Scan(&p.builderFree, &p.unrelatedFree)
	return p
}

func TestBuildDeferredIndexes_ReleasesOnlyBuilderLockBeforeDisconnect(t *testing.T) {
	observer := freshPool(t, "deferred_unlock")
	cfg := observer.Config()
	atClose := make(chan buildLockProbe, 1)
	cfg.ConnConfig.BuildFrontend = func(r io.Reader, w io.Writer) *pgproto3.Frontend {
		return pgproto3.NewFrontend(r, buildTerminateWriter{w, func() {
			ctx, cancel := context.WithTimeout(context.Background(), buildCloseTimeout)
			defer cancel()
			atClose <- probeBuildLocks(ctx, observer)
		}})
	}
	builder, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer builder.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	conn, err := openBuildSession(ctx, builder)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	_, err = conn.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", unrelatedBuildLock)
	if err != nil {
		t.Fatal(err)
	}
	if p := probeBuildLocks(ctx, observer); p.err != nil || p.builderFree || p.unrelatedFree {
		t.Fatalf("setup: expected both session locks held, got %+v", p)
	}
	cancel()
	closeBuildSession(conn)
	select {
	case p := <-atClose:
		if p.err != nil || !p.builderFree || p.unrelatedFree {
			t.Fatalf("before Terminate only the builder lock should be available, got %+v", p)
		}
	default:
		t.Fatal("did not observe the builder session's Terminate message")
	}
}
