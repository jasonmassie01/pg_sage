package fleet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/executor"
)

const (
	controlMaxConns = 2
	// guardMaxConns is one agent role change: its transaction and the
	// receipt that is committed beside it.
	guardMaxConns = 2
	// controlStatementTimeout is the longest a control statement may run:
	// the pool answers the stop switch, sign-in, /ready and the recording of
	// results, so nothing slow belongs on it.
	controlStatementTimeout = 5 * time.Second
	// changeIdleTime closes the lease and change connections soon after a
	// change, so at rest a database keeps one read and one control session.
	changeIdleTime = time.Minute
)

// Pools are the connections of one database besides its read pool
// (DatabaseInstance.Pool). A running change uses only Lease and Change, so
// it can never keep the stop switch or sign-in waiting.
type Pools struct {
	Control *pgxpool.Pool
	Lease   *pgxpool.Pool
	// Change is the separate action role's pool when there is one, else a
	// pool of pg_sage's own role.
	Change *pgxpool.Pool
	// Guard changes agent roles and grants. On an install with one database
	// the agent registry holds connections of the read pool meanwhile.
	Guard  *pgxpool.Pool
	action bool // Change is the caller's action pool, closed by its owner
}

// OpenPools opens the control, lease and change pools beside read, with
// read's connection settings. action is the pool of the separate action
// role (action_dsn), nil without one. They connect lazily, apart from one
// control connection, so a database that is down fails later, where it is
// reported.
func OpenPools(ctx context.Context, read, action *pgxpool.Pool) (Pools, error) {
	if read == nil {
		return Pools{}, errors.New("open database pools: no read pool")
	}
	p := Pools{Change: action, action: action != nil}
	var err error
	if p.Control, err = siblingPool(ctx, read, controlMaxConns, 1, limitStatements); err != nil {
		return Pools{}, fmt.Errorf("open the control pool: %w", err)
	}
	if p.Lease, err = siblingPool(ctx, read, executor.LeasePoolMaxConns(), 0, nil); err != nil {
		p.Close()
		return Pools{}, fmt.Errorf("open the lease pool: %w", err)
	}
	if p.Guard, err = siblingPool(ctx, read, guardMaxConns, 0, nil); err != nil {
		p.Close()
		return Pools{}, fmt.Errorf("open the agent role pool: %w", err)
	}
	if p.Change != nil {
		return p, nil
	}
	if p.Change, err = siblingPool(ctx, read, executor.ActionPoolMaxConns(), 0, nil); err != nil {
		p.Close()
		return Pools{}, fmt.Errorf("open the change pool: %w", err)
	}
	return p, nil
}

// siblingPool opens a pool of its own size on read's database. The config
// copy keeps read's role, TLS, token refresh and session settings.
func siblingPool(ctx context.Context, read *pgxpool.Pool, maxConns, minConns int32,
	setup func(context.Context, *pgx.Conn) error) (*pgxpool.Pool, error) {
	pc := read.Config()
	pc.MaxConns, pc.MinConns, pc.MinIdleConns = maxConns, minConns, 0
	pc.MaxConnIdleTime = changeIdleTime
	if inherited := pc.AfterConnect; setup != nil {
		pc.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if inherited != nil {
				if err := inherited(ctx, conn); err != nil {
					return err
				}
			}
			return setup(ctx, conn)
		}
	}
	return pgxpool.NewWithConfig(ctx, pc)
}

func limitStatements(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, fmt.Sprintf("/* pg_sage */ SET statement_timeout = %d",
		controlStatementTimeout.Milliseconds()))
	if err != nil {
		return fmt.Errorf("limit control statements: %w", err)
	}
	return nil
}

// Close closes the pools OpenPools opened. It waits for their users.
func (p Pools) Close() {
	for _, pool := range []*pgxpool.Pool{p.Change, p.Guard, p.Lease, p.Control} {
		if pool != nil && (!p.action || pool != p.Change) {
			pool.Close()
		}
	}
}

// closePools closes every pool of a removed instance but the read pool.
func (inst *DatabaseInstance) closePools() {
	for _, pool := range []*pgxpool.Pool{inst.Change, inst.ActionPool, inst.Guard,
		inst.Lease, inst.Control} {
		if pool != nil {
			pool.Close() // closing the action pool twice is harmless
		}
	}
}

// ControlPool is inst's control pool; an instance built without one (an
// agent database, a test) uses its only pool.
func (inst *DatabaseInstance) ControlPool() *pgxpool.Pool {
	if inst.Control != nil {
		return inst.Control
	}
	return inst.Pool
}

// GuardPool is where agent roles and grants change; an instance built without
// one uses its only pool.
func (inst *DatabaseInstance) GuardPool() *pgxpool.Pool {
	if inst.Guard != nil {
		return inst.Guard
	}
	return inst.Pool
}

// ControlForDatabase is PoolForDatabase for sign-in, sessions and /ready:
// the control pool of the same instance.
func (m *DatabaseManager) ControlForDatabase(name string) *pgxpool.Pool {
	read := m.PoolForDatabase(name)
	if read == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, inst := range m.instances {
		if inst.Pool == read {
			return inst.ControlPool()
		}
	}
	return read
}
