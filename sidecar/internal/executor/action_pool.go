package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrActionIdentityUnavailable reports that the separate action identity
// (action_dsn) cannot be reached: the change is not run on the
// observation role instead, which lacks the rights by design.
var ErrActionIdentityUnavailable = errors.New("action identity unavailable")

// ActionPoolMaxConns sizes the change pool, whichever role it runs as:
// every running change may hold two connections at once (a CONCURRENTLY
// build and its gate, or a watched VACUUM and its cancel), and one more
// stays free for the clean-up and for backend cancel and terminate.
func ActionPoolMaxConns() int32 { return 2*maxConcurrentDDL + 1 }

// LeasePoolMaxConns sizes the lease pool: a change holds one connection
// for its advisory lock from start to end.
func LeasePoolMaxConns() int32 { return maxConcurrentDDL }

// Pools are the executor's connections besides the pool it reads with, so
// a running change can never starve the stop switch, sign-in or the
// recording of its own result. A nil pool falls back to the read pool.
type Pools struct {
	// Control answers short control reads and writes: the stop switch,
	// attempts, claims and results. It is not the control *database's*
	// pool, which holds the standing policy.
	Control *pgxpool.Pool
	// Lease holds a change's advisory lock.
	Lease *pgxpool.Pool
	// Change runs the statement, unless action_dsn names a separate role.
	Change *pgxpool.Pool
}

// WithPools gives the executor its pools; the caller closes them.
func (e *Executor) WithPools(p Pools) *Executor {
	e.pools = p
	if p.Control != nil {
		e.recs = newRecommendationStore(p.Control)
	}
	return e
}

func (e *Executor) controlDB() *pgxpool.Pool { return firstPool(e.pools.Control, e.pool) }

func (e *Executor) leaseDB() *pgxpool.Pool { return firstPool(e.pools.Lease, e.pool) }

// signalDB is where a session is ended or cancelled: the action role's
// spare connection, else a control connection, because the session may be
// what holds the running change up.
func (e *Executor) signalDB() *pgxpool.Pool {
	return firstPool(e.actionPool, e.pools.Control, e.pool)
}

func firstPool(pools ...*pgxpool.Pool) *pgxpool.Pool {
	for _, p := range pools {
		if p != nil {
			return p
		}
	}
	return nil
}

// actionIdentityProbe bounds the reachability check of the action pool
// before a change runs.
const actionIdentityProbe = 5 * time.Second

// WithActionPool gives the executor a second, acting identity
// (security-09): the changes Apply runs, their rollbacks and backend
// cancel/terminate use it; reads and pg_sage's own sage writes stay on
// pg_sage's role. Nil keeps the single identity.
func (e *Executor) WithActionPool(p *pgxpool.Pool) *Executor {
	e.actionPool = p
	return e
}

// HasActionIdentity reports whether changes run as a separate role.
func (e *Executor) HasActionIdentity() bool { return e.actionPool != nil }

// actionDB is the pool that changes run on: the action identity when
// configured, else the change pool.
func (e *Executor) actionDB() *pgxpool.Pool {
	return firstPool(e.actionPool, e.pools.Change, e.pool)
}

// checkActionIdentity confirms the action identity answers before a
// change runs. Without one it is a no-op; a cancelled caller is reported
// as its own cancellation.
func (e *Executor) checkActionIdentity(ctx context.Context) error {
	if e.actionPool == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check the action identity: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, actionIdentityProbe)
	defer cancel()
	if err := e.actionPool.Ping(pctx); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("check the action identity: %w", ctx.Err())
		}
		return fmt.Errorf("%w: the action_dsn role does not answer (%v); the change "+
			"was not run, observation continues", ErrActionIdentityUnavailable, err)
	}
	return nil
}
