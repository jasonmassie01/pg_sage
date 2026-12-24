package agentguard

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
)

// An AgentAttempt needs a separately committed receipt while the transaction
// holding the target lock remains open. Never allow the transactions waiting
// on that lock to borrow every session from the receipt's pool.
type changeCapacity struct {
	inUse int32
	wake  chan struct{}
}

// The API and background work can construct separate managers for one pool.
// Track it only while in use. The PostgreSQL locks still serialize replicas.
var changeSlots = struct {
	sync.Mutex
	byPool map[*pgxpool.Pool]*changeCapacity
}{byPool: make(map[*pgxpool.Pool]*changeCapacity)}

// ReserveChange admits a target transaction, counting a principal or lease
// hold when it uses the same pool. Use the returned context for acquiring
// the transaction and lock only. Release once the transaction has ended.
// Other users of the pool can still exhaust it. Receipt writes retain their
// own short deadline and must succeed before any change.
func ReserveChange(ctx context.Context, pool *pgxpool.Pool, samePoolHold bool) (
	context.Context, func(), error) {
	return reserveChange(ctx, pool, samePoolHold, false)
}

// Unfreeze can already hold a review transaction in the target pool.
// Refuse immediately in that case so the review releases its connection.
func reserveChange(ctx context.Context, pool *pgxpool.Pool, samePoolHold, inReview bool) (
	context.Context, func(), error) {
	need := int32(1)
	if samePoolHold {
		need++
	}
	if pool == nil {
		return nil, nil, ErrUnavailable
	}
	limit := pool.Stat().MaxConns() - 1
	if limit < need {
		return nil, nil, fmt.Errorf("%w: agent change needs %d target connections",
			ErrUnavailable, need+1)
	}
	wait, cancel := context.WithTimeout(ctx, roleLockWait)
	for wait.Err() == nil {
		changeSlots.Lock()
		slot := changeSlots.byPool[pool]
		if slot == nil {
			slot = &changeCapacity{wake: make(chan struct{})}
			changeSlots.byPool[pool] = slot
		}
		if slot.inUse+need <= limit {
			slot.inUse += need
			changeSlots.Unlock()
			return wait, sync.OnceFunc(func() {
				cancel()
				slot.release(pool, need)
			}), nil
		}
		wake := slot.wake
		changeSlots.Unlock()
		if inReview && samePoolHold {
			cancel()
			return nil, nil, fmt.Errorf("%w: target busy, retry unfreeze", ErrUnavailable)
		}
		select {
		case <-wait.Done():
		case <-wake:
		}
	}
	cancel()
	return nil, nil, fmt.Errorf("waiting for agent change capacity: %w", wait.Err())
}

func (s *changeCapacity) release(pool *pgxpool.Pool, need int32) {
	changeSlots.Lock()
	defer changeSlots.Unlock()
	s.inUse -= need
	close(s.wake)
	if s.inUse == 0 {
		delete(changeSlots.byPool, pool)
	} else {
		s.wake = make(chan struct{})
	}
}
