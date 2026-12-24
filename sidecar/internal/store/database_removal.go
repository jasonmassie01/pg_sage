package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrRemovalChanged = errors.New("registration changed; refresh Fleet")

// RemovalKey identifies the reviewed registration, including its physical
// endpoint and policy. DatabaseRecord never contains the stored passwords.
// Authorization remains a separate admin check.
func (r DatabaseRecord) RemovalKey() string {
	if r.ID <= 0 || r.UpdatedAt.IsZero() || r.CreatedAt.IsZero() {
		return ""
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// DeleteReviewed checks the registration again after acquiring the row lock.
// A replacement may have committed while the handler waited for Fleet.
func (s *DatabaseStore) DeleteReviewed(ctx context.Context, rec DatabaseRecord) error {
	key := rec.RemovalKey()
	if key == "" {
		return ErrRemovalChanged
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		row, err := scanDatabaseRecord(tx.QueryRow(ctx, `/* pg_sage */
            SELECT `+databaseColumns+` FROM sage.databases WHERE id = $1 FOR UPDATE`, rec.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRemovalChanged
		}
		if err != nil {
			return fmt.Errorf("check registration %d before removal: %w", rec.ID, err)
		}
		if row.RemovalKey() != key {
			return ErrRemovalChanged
		}
		tag, err := tx.Exec(ctx, `/* pg_sage */ DELETE FROM sage.databases WHERE id = $1`, rec.ID)
		if err != nil {
			return fmt.Errorf("remove registration %d: %w", rec.ID, err)
		}
		if tag.RowsAffected() != 1 {
			return ErrRemovalChanged
		}
		return nil
	})
}
