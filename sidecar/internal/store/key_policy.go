package store

import (
	"errors"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrKeyMissing    = errors.New("original pg_sage encryption key is missing")
	ErrNoKeyLocation = errors.New("no persistent location for the pg_sage encryption key")
)

type keyFailureState struct {
	db     *pgxpool.Pool
	reason error
}

var keyFailurePolicy atomic.Pointer[keyFailureState]

// SetKeyFailure binds a store failure to the active control pool. Other
// databases used by maintenance commands are unaffected.
func SetKeyFailure(db *pgxpool.Pool, reason error) {
	if reason == nil || db == nil {
		keyFailurePolicy.Store(nil)
		return
	}
	keyFailurePolicy.Store(&keyFailureState{db, reason})
}

func keyFailure(db *pgxpool.Pool) error {
	if policy := keyFailurePolicy.Load(); policy != nil && policy.db == db {
		return policy.reason
	}
	return nil
}
