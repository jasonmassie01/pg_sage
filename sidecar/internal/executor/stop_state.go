package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/policy"
)

// StopRead is one reading of the emergency-stop switch. The zero value is
// StopUnknown, so a forgotten assignment never reads as "go".
type StopRead int

const (
	// StopUnknown: the switch could not be read. Nothing new starts; a
	// running change goes on, because nobody asked for it to end.
	StopUnknown StopRead = iota
	// StopClear: changes may start.
	StopClear
	// StopSet: a person stopped all changes.
	StopSet
)

func (s StopRead) String() string {
	switch s {
	case StopClear:
		return "clear"
	case StopSet:
		return "stopped"
	}
	return "unknown"
}

var (
	// ErrStopUnknown holds a change while the stop switch cannot be read.
	ErrStopUnknown = errors.New("pg_sage cannot read the stop switch, so it starts nothing new")
	// ErrNoConnections holds a change that would take the database's last
	// free connections.
	ErrNoConnections = errors.New("the database has too few free connections for a change")
)

// StartHoldCode is the reason code of an error that only holds a change
// back for now: the same request may succeed later. It is "" for any other
// error, a refusal included.
func StartHoldCode(err error) string {
	switch {
	case errors.Is(err, ErrStopUnknown):
		return string(policy.ReasonStopUnknown)
	case errors.Is(err, ErrNoConnections):
		return "connections"
	case errors.Is(err, ErrDDLSlotUnavailable):
		return "other_change"
	case errors.Is(err, ErrOlderSnapshot):
		return "other_work"
	}
	return ""
}

const (
	// minFreeConnections a change needs before it starts: one for its lease
	// and three for itself, and two left for the application (own setting).
	minFreeConnections = 6
	// controlAcquireWait bounds the wait for a control connection;
	// startCheckTimeout bounds a whole start check.
	controlAcquireWait = 2 * time.Second
	startCheckTimeout  = 7 * time.Second
)

// StopState reads the switch on the control pool.
func (e *Executor) StopState(ctx context.Context) (StopRead, error) {
	e.policyMu.RLock()
	check, read := e.emergencyStopFn, e.stopReader
	e.policyMu.RUnlock()
	switch {
	case check != nil && check(ctx):
		return StopSet, nil
	case check != nil:
		return StopClear, nil
	case read != nil:
		return stopReadOf(read(ctx))
	}
	return ReadStopState(ctx, e.controlDB())
}

// ReadStopState reads the switch of pool's database.
func ReadStopState(ctx context.Context, pool *pgxpool.Pool) (StopRead, error) {
	readCtx, cancel := context.WithTimeout(ctx, startCheckTimeout)
	defer cancel()
	return stopReadOf(ReadEmergencyStop(readCtx, pool))
}

func stopReadOf(state EmergencyStopState, err error) (StopRead, error) {
	switch {
	case err != nil:
		return StopUnknown, err
	case state.Stopped:
		return StopSet, nil
	}
	return StopClear, nil
}

// stopBlocks reports that no change may start: the switch is on or
// unknown.
func (e *Executor) stopBlocks(ctx context.Context) bool {
	state, _ := e.StopState(ctx)
	return state != StopClear
}

// stopRefusal is why the switch holds a change back, nil when it does not.
func (e *Executor) stopRefusal(ctx context.Context) error {
	switch state, err := e.StopState(ctx); state {
	case StopClear:
		return nil
	case StopSet:
		return errors.New("emergency stop active")
	default:
		return fmt.Errorf("%w: %w", ErrStopUnknown, err)
	}
}

// ReadyToStart reports whether sql may start now: the stop switch can be
// read and the database has free connections. A switch that is on is no
// hold: the standing gate refuses it. Ending or cancelling a session needs
// no free connection, because it is how a person gets one back.
//
// The check is bounded by itself, so a caller that hangs up does not turn
// into a hold. An executor without a database is left to the gate.
func (e *Executor) ReadyToStart(ctx context.Context, sql string) error {
	if e.pool == nil && !e.hasStopHook() {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	if state, err := e.StopState(ctx); state == StopUnknown {
		return fmt.Errorf("%w: %w", ErrStopUnknown, err)
	}
	if _, _, signal := parseBackendSignal(sql); signal {
		return nil
	}
	if err := e.checkFreeConnections(ctx); err != nil {
		return err
	}
	return e.checkSnapshots(ctx, sql)
}

func (e *Executor) hasStopHook() bool {
	e.policyMu.RLock()
	defer e.policyMu.RUnlock()
	return e.emergencyStopFn != nil || e.stopReader != nil
}

func (e *Executor) checkFreeConnections(ctx context.Context) error {
	e.policyMu.RLock()
	count := e.freeConnFn
	e.policyMu.RUnlock()
	if count == nil {
		if e.pool == nil {
			return nil // no database: nothing could run either
		}
		count = e.freeConnections
	}
	readCtx, cancel := context.WithTimeout(ctx, startCheckTimeout)
	defer cancel()
	free, err := count(readCtx)
	if err != nil {
		return fmt.Errorf("%w: they could not be counted: %w", ErrNoConnections, err)
	}
	if free < minFreeConnections {
		return fmt.Errorf("%w: %d free, a change needs %d", ErrNoConnections,
			max(free, 0), minFreeConnections)
	}
	return nil
}

// numbackends also counts a few background workers, which errs on the safe
// side; pg_stat_activity would hide other roles' sessions from a role
// without pg_read_all_stats.
const freeConnectionsSQL = `/* pg_sage executor */
SELECT pg_catalog.current_setting('max_connections')::int
     - pg_catalog.current_setting('superuser_reserved_connections')::int
     - COALESCE(pg_catalog.current_setting('reserved_connections', true)::int, 0)
     - COALESCE((SELECT sum(numbackends) FROM pg_catalog.pg_stat_database), 0)::int`

func (e *Executor) freeConnections(ctx context.Context) (int, error) {
	var free int
	if err := e.controlDB().QueryRow(ctx, freeConnectionsSQL).Scan(&free); err != nil {
		return 0, fmt.Errorf("count free connections: %w", err)
	}
	return free, nil
}

// checkIntentStart holds an intent back before its lease is taken. An
// intent without a lease (a signal, a setting, taking access away) needs
// one connection at most and is not held here.
func (e *Executor) checkIntentStart(ctx context.Context, intent ActionIntent) error {
	if _, leased := leaseSpecFor(intent); !leased {
		return nil
	}
	if err := e.checkFreeConnections(ctx); err != nil {
		return err
	}
	return e.checkSnapshots(ctx, intentStatement(intent))
}

// WithStopReader replaces the durable read behind StopState (nil: the
// control pool).
func (e *Executor) WithStopReader(read func(context.Context) (EmergencyStopState, error)) {
	e.policyMu.Lock()
	defer e.policyMu.Unlock()
	e.stopReader = read
}

// WithFreeConnections replaces the count of free connections (nil: asks
// the database).
func (e *Executor) WithFreeConnections(count func(context.Context) (int, error)) {
	e.policyMu.Lock()
	defer e.policyMu.Unlock()
	e.freeConnFn = count
}
