package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EmergencyStopActorSystem attributes emergency-stop transitions that no
// signed-in user requested, such as a stop restored from an unreadable flag.
const EmergencyStopActorSystem = "system"

// EmergencyStopState is the persisted emergency_stop row.
type EmergencyStopState struct {
	Stopped   bool
	UpdatedBy string
	UpdatedAt time.Time
	// TxID is the creator of this durable row version. It stays inside the sidecar.
	TxID string `json:"-"`
}

// ReadEmergencyStop returns the persisted emergency_stop flag and who last
// changed it. A missing row means the flag was never set: not stopped. It
// waits at most controlAcquireWait for a connection. An error means the
// flag is unknown (StopUnknown), never that it is on or off.
func ReadEmergencyStop(
	ctx context.Context, pool *pgxpool.Pool,
) (EmergencyStopState, error) {
	if pool == nil {
		return EmergencyStopState{}, errors.New("reading emergency_stop: no pool")
	}
	acquireCtx, cancel := context.WithTimeout(ctx, controlAcquireWait)
	conn, err := pool.Acquire(acquireCtx)
	cancel()
	if err != nil {
		return EmergencyStopState{}, fmt.Errorf("reading emergency_stop: %w", err)
	}
	defer conn.Release()
	var value, by, txID string
	var at time.Time
	err = conn.QueryRow(ctx,
		`/* pg_sage executor */ SELECT value, COALESCE(updated_by, ''), updated_at,
		 xmin::text FROM sage.config WHERE key = 'emergency_stop'
		 AND COALESCE(database_id, 0) = 0`,
	).Scan(&value, &by, &at, &txID)
	if errors.Is(err, pgx.ErrNoRows) {
		return EmergencyStopState{}, nil
	}
	if err != nil {
		return EmergencyStopState{}, fmt.Errorf("reading emergency_stop: %w", err)
	}
	return EmergencyStopState{
		Stopped: value == "true", UpdatedBy: by, UpdatedAt: at, TxID: txID,
	}, nil
}

// SetEmergencyStop upserts the emergency_stop flag in sage.config as actor
// and appends the transition to sage.config_audit in the same statement, so
// no durable transition exists without its audit row.
func SetEmergencyStop(
	ctx context.Context, pool *pgxpool.Pool, stopped bool, actor string,
) error {
	_, err := WriteEmergencyStop(ctx, pool, stopped, actor)
	return err
}

// WriteEmergencyStop captures the row version from the same audited
// statement. A follow-up SELECT could pick up another writer's stop.
func WriteEmergencyStop(
	ctx context.Context, pool *pgxpool.Pool, stopped bool, actor string,
) (EmergencyStopState, error) {
	var state EmergencyStopState
	val := "false"
	if stopped {
		val = "true"
	}
	if actor == "" {
		return state, fmt.Errorf("setting emergency_stop to %s: actor is required", val)
	}
	if pool == nil {
		return state, errors.New("setting emergency_stop: no pool")
	}
	err := pool.QueryRow(ctx,
		`/* pg_sage executor */ WITH prev AS (
			SELECT value FROM sage.config
			WHERE key = 'emergency_stop' AND COALESCE(database_id, 0) = 0
		), upsert AS (
			INSERT INTO sage.config (key, value, updated_at, updated_by)
			VALUES ('emergency_stop', $1, now(), $2)
			ON CONFLICT (key, COALESCE(database_id, 0)) DO UPDATE
			SET value = $1, updated_at = now(), updated_by = $2
			RETURNING value, updated_at, xmin::text AS tx_id
		), audited AS (
			INSERT INTO sage.config_audit (key, old_value, new_value, changed_by_actor)
			SELECT 'emergency_stop', (SELECT value FROM prev), upsert.value, $2
			FROM upsert RETURNING 1
		)
		SELECT updated_at, tx_id FROM upsert CROSS JOIN audited`,
		val, actor,
	).Scan(&state.UpdatedAt, &state.TxID)
	if err != nil {
		return EmergencyStopState{}, fmt.Errorf("setting emergency_stop to %s: %w", val, err)
	}
	state.Stopped, state.UpdatedBy = stopped, actor
	return state, nil
}
