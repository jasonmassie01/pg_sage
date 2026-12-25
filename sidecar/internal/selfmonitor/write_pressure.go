package selfmonitor

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// WritePressure contains no query, arguments, error message or subject.
// A read can never clear an observed write failure.
type WritePressure struct {
	Code      string
	At, Saved time.Time
}

type WriteWatch struct {
	mu         sync.Mutex
	last, disk WritePressure
}

func WatchWrites(pool *pgxpool.Pool) *WriteWatch {
	if pool == nil {
		return nil
	}
	w, _ := pool.Config().ConnConfig.Tracer.(*WriteWatch)
	return w
}

// Observations returns both errors under one lock. A read-only transaction
// cannot replace stronger evidence of a disk failure, or be lost behind it.
func (w *WriteWatch) Observations() (latest, disk WritePressure) {
	if w == nil {
		return latest, disk
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last, w.disk
}

func (w *WriteWatch) saved() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last.Code != "" {
		w.last.Saved = time.Now().UTC()
		if w.disk.Code != "" {
			w.disk.Saved = w.last.Saved
		}
	}
}

func (w *WriteWatch) observe(tag pgconn.CommandTag, err error) {
	if err == nil {
		if tag.Insert() || tag.Update() || tag.Delete() {
			w.saved()
		}
		return
	}
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || (pg.Code != "53100" && pg.Code != "25006") {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.last = WritePressure{Code: pg.Code, At: time.Now().UTC()}
	if pg.Code == "53100" {
		w.disk = w.last
	}
}

func (*WriteWatch) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData,
) context.Context {
	return ctx
}

func (w *WriteWatch) TraceQueryEnd(_ context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	w.observe(d.CommandTag, d.Err)
}

func (*WriteWatch) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData,
) context.Context {
	return ctx
}

func (w *WriteWatch) TraceBatchQuery(_ context.Context, _ *pgx.Conn, d pgx.TraceBatchQueryData) {
	w.observe(d.CommandTag, d.Err)
}

func (w *WriteWatch) TraceBatchEnd(_ context.Context, _ *pgx.Conn, d pgx.TraceBatchEndData) {
	if d.Err != nil {
		w.observe(pgconn.CommandTag{}, d.Err)
	}
}

func (*WriteWatch) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn,
	_ pgx.TraceCopyFromStartData) context.Context {
	return ctx
}

func (w *WriteWatch) TraceCopyFromEnd(_ context.Context, _ *pgx.Conn, d pgx.TraceCopyFromEndData) {
	if d.Err == nil && strings.HasPrefix(d.CommandTag.String(), "COPY ") {
		w.saved()
		return
	}
	w.observe(d.CommandTag, d.Err)
}
