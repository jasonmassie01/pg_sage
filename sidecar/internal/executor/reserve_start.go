package executor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

var ErrOlderSnapshot = errors.New("a long report or backup may delay this index build")

type reservationKey struct{}
type startReservation struct {
	owner     *Executor
	available atomic.Bool
}

// ReserveStart must precede a single-use approval. Only one acquisition on the
// matching executor may borrow this slot. The caller releases it after recording
// the outcome, including a declined, expired or superseded approval.
func (e *Executor) ReserveStart(ctx context.Context, sql string) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	if err := e.ReadyToStart(ctx, sql); err != nil {
		return ctx, nil, err
	}
	if _, _, signal := parseBackendSignal(sql); signal {
		return ctx, func() {}, nil
	}
	free, err := e.waitForChange(ctx)
	if err != nil {
		return ctx, nil, err
	}
	res := &startReservation{owner: e}
	res.available.Store(true)
	release := sync.OnceFunc(func() { res.available.Store(false); free() })
	return context.WithValue(ctx, reservationKey{}, res), release, nil
}

func (e *Executor) borrowStart(ctx context.Context) bool {
	r, _ := ctx.Value(reservationKey{}).(*startReservation)
	return r != nil && r.owner == e && r.available.CompareAndSwap(true, false)
}

func (e *Executor) waitForChange(ctx context.Context) (func(), error) {
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	release, err := e.acquireDDLSlot(wait)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, ErrDDLSlotUnavailable
	}
	return release, err
}

// Autovacuum and this check's own snapshot do not hold the build back. PostgreSQL
// hides other roles' snapshots without pg_read_all_stats. The lock limit still applies.
const longSnapshotSQL = `/* pg_sage executor */
 SELECT EXISTS (
 SELECT 1 FROM pg_catalog.pg_stat_activity
 WHERE datname=current_database() AND pid <> pg_backend_pid()
   AND backend_type <> 'autovacuum worker' AND backend_xmin IS NOT NULL
   AND xact_start < clock_timestamp() - ($1::bigint * interval '1 millisecond'))`

func (e *Executor) checkSnapshots(ctx context.Context, sql string) error {
	if e.pool == nil {
		return nil
	}
	switch timeoutClassOf(sql) {
	case classIndexBuild, classReindex:
	default:
		return nil
	}
	age := e.snapshotAge
	if age <= 0 {
		age = 5 * time.Minute
	}
	check, cancel := context.WithTimeout(ctx, startCheckTimeout)
	defer cancel()
	var old bool
	if err := e.controlDB().QueryRow(check, longSnapshotSQL,
		age.Milliseconds()).Scan(&old); err != nil {
		return fmt.Errorf("%w: could not check active snapshots: %w", ErrOlderSnapshot, err)
	}
	if old {
		return ErrOlderSnapshot
	}
	return nil
}
