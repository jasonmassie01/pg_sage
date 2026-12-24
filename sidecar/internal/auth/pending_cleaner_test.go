package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Expiry and concurrent arrivals use real PostgreSQL in pending_identity_test.
// StartSessionCleaner_ExitsMidRun exercises repeated errors before cancellation.
func TestPendingCleanupUnavailableAndCanceled(t *testing.T) {
	if err := CleanPendingUsers(t.Context(), nil); err == nil ||
		!strings.Contains(err.Error(), "no database pool") {
		t.Fatalf("missing pool error = %v", err)
	}
	pool := setupPhase2Pool(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := CleanPendingUsers(ctx, pool); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled cleanup = %v", err)
	}
}
