package permission

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

// SQL writes, stale versions and persistence are covered by the API
// round-trip test. Rejections here must not acquire a database connection.
func TestStoreRejectsInvalidConsentBeforeOpeningTransaction(t *testing.T) {
	store := NewStore(nil, nil, "app", "")
	var missing *Store
	for _, tc := range []struct {
		store   *Store
		mode    Permission
		version int64
		actor   string
		want    error
	}{
		{missing, AskMe, 1, "operator", ErrUnavailable},
		{store, Watch, 1, "operator", ErrUnavailable},
		{store, AskMe, 0, "operator", ErrInvalid},
		{store, "invalid", 1, "operator", ErrInvalid},
		{store, ActFor, 1, " ", ErrInvalid},
		{NewStore(nil, nil, "app", "watch"), ActFor, 1, "operator", ErrFile},
	} {
		got, err := tc.store.Save(t.Context(), tc.mode, tc.version, tc.actor)
		if !errors.Is(err, tc.want) || got != (Record{}) {
			t.Errorf("mode %q version %d: %v, %v, want empty and %v",
				tc.mode, tc.version, got, err, tc.want)
		}
	}
}

type failedPermissionTx struct {
	pgx.Tx
	failure error
	bounded bool
}

func (tx *failedPermissionTx) Rollback(ctx context.Context) error {
	_, ok := ctx.Deadline()
	tx.bounded = ok && ctx.Err() == nil
	return tx.failure
}

func TestPermissionRollbackRetainsPrimaryFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	problem := errors.New("connection closed")
	for _, failure := range []error{nil, pgx.ErrTxClosed, problem} {
		tx := &failedPermissionTx{failure: failure}
		primary := ErrConflict
		rollbackPermission(ctx, tx, &primary)
		if !tx.bounded || !errors.Is(primary, ErrConflict) ||
			errors.Is(primary, problem) != (failure == problem) ||
			errors.Is(primary, pgx.ErrTxClosed) {
			t.Fatalf("rollback %v bounded %t result %v", failure, tx.bounded, primary)
		}
	}
}
