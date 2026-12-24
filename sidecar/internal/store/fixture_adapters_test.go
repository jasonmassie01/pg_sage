package store

import (
	"context"
	"fmt"
	"time"
)

// Construct discovery and queue states for database lifecycle tests.

// Adopt hands an enrolled member to its owner: the TTL is cleared and the
// trust guard lets the normal trust paths change it from now on.
func (s *DiscoveryStore) Adopt(ctx context.Context, rowID int64, userID int) error {
	return s.AdoptRegistration(ctx, rowID, userID, nil)
}

// ExtendTTL pushes an enrolled, unadopted member's expiry hours further
// (from now when it is already due) and returns the new expiry.
func (s *DiscoveryStore) ExtendTTL(ctx context.Context, rowID int64, hours, userID int) (
	time.Time, error) {
	return s.ExtendRegistrationTTL(ctx, rowID, hours, userID, nil)
}

// MarkUncertain separates unresolved effects from retryable apply failures.
func (s *ActionStore) MarkUncertain(ctx context.Context, id int, status string) error {
	if status != "indeterminate" && status != "executed_but_unrecorded" {
		return fmt.Errorf("invalid uncertain status %q", status)
	}
	tag, err := s.pool.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
        SET status=$2,verification_status=$2,attempt_count=attempt_count+1,
            last_attempt_at=now(),cooldown_until=NULL,
            reason='Inspect the durable execution attempt and target before any retry.'
        WHERE id=$1 AND status='approved'`, id, status)
	if err != nil {
		return fmt.Errorf("mark uncertain action %d: %w", id, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("action %d is no longer approved", id)
	}
	return nil
}
