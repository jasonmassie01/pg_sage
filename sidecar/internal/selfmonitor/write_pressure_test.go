package selfmonitor

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestWritePressureObservationIsScoped(t *testing.T) {
	cfg := new(pgx.ConnConfig)
	ConfigureConn(cfg)
	tracer, ok := cfg.Tracer.(*WriteWatch)
	if !ok {
		t.Fatal("no writer observation")
	}
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: &pgconn.PgError{Code: "53100"}})
			_ = tracer.Last()
		}()
	}
	wg.Wait()
	failure := tracer.Last()
	if failure.Code != "53100" || failure.At.IsZero() {
		t.Fatal(failure)
	}
	tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: &pgconn.PgError{Code: "23505"}})
	tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("SELECT 1")})
	if tracer.Last() != failure {
		t.Fatal("read cleared full disk")
	}
	tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("INSERT 0 1")})
	got := tracer.Last()
	if !got.Saved.After(time.Time{}) || got.Code != "53100" {
		t.Fatal(got)
	}
	tracer.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{Err: &pgconn.PgError{Code: "25006"}})
	if tracer.Last().Code != "25006" {
		t.Fatal("read-only batch missed")
	}
	other := new(pgx.ConnConfig)
	ConfigureConn(other)
	if other.Tracer.(*WriteWatch).Last().Code != "" {
		t.Fatal("mixed two databases")
	}
}

func TestCopyDirectionAndOverlappingFailures(t *testing.T) {
	var w WriteWatch
	ctx := context.Background()
	w.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: &pgconn.PgError{Code: "53100"}})
	failed := w.Last()
	copyTag := pgconn.NewCommandTag("COPY 8")
	w.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: copyTag})
	if w.Last() != failed {
		t.Fatal("COPY TO may read rows without saving anything")
	}
	w.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{Err: &pgconn.PgError{Code: "25006"}})
	latest, disk := w.Observations()
	if latest.Code != "25006" || latest.At.IsZero() || disk != failed {
		t.Fatalf("overlap lost an observation: %+v %+v", latest, disk)
	}
	w.TraceCopyFromEnd(ctx, nil, pgx.TraceCopyFromEndData{CommandTag: copyTag})
	latest, disk = w.Observations()
	if latest.Saved.IsZero() || !disk.Saved.Equal(latest.Saved) || !disk.At.Equal(failed.At) {
		t.Fatalf("COPY FROM was not observed: %+v %+v", latest, disk)
	}
}

func (w *WriteWatch) Last() WritePressure {
	latest, _ := w.Observations()
	return latest
}
