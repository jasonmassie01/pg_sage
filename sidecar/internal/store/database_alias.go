package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/config"
)

// ErrAliasConflict covers stale registrations and occupied names. Neither
// permits taking over an existing identity or retrying another registration.
var ErrAliasConflict = errors.New("registration changed or alias unavailable. Refresh Fleet")

// RepairAlias leaves the member offline for a separate review of permissions,
// pending work and historical receipts. It never opens a monitored connection
// or updates grant bindings, queued actions, physical targets or credentials.
func (s *DatabaseStore) RepairAlias(ctx context.Context, id int, previous, name string,
	revision time.Time) (*DatabaseRecord, error) {
	if err := config.ValidateDatabaseName(name); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	if id <= 0 || revision.IsZero() || revision.Nanosecond()%1000 != 0 {
		return nil, fmt.Errorf("%w: a registration ID and exact updated_at are required",
			ErrValidation)
	}
	if config.ValidateDatabaseName(previous) == nil {
		return nil, ErrAliasConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	row, err := scanDatabaseRecord(s.pool.QueryRow(ctx, `/* pg_sage */
		UPDATE sage.databases SET name=$1, enabled=false, updated_at=clock_timestamp()
		WHERE id=$2 AND name=$3 AND updated_at=$4
		AND NOT EXISTS (SELECT 1 FROM sage.user_database_grants WHERE database_name=$1)
		RETURNING `+databaseColumns,
		name, id, previous, revision))
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows), errors.As(err, &pg) && pg.Code == "23505":
		return nil, ErrAliasConflict
	case err != nil:
		return nil, fmt.Errorf("renaming registration %d: %w", id, err)
	}
	return &row, nil
}
