package executor

import (
	"errors"
	"testing"
)

// A malformed snapshot must stop the operation before any DDL. Valid snapshots,
// recorded failures and restart behavior are covered by the replacement DB tests.
func TestIndexRecoveryMissingOriginalOutcomeNeverRuns(t *testing.T) {
	for name, before := range map[string]map[string]any{
		"nil":        nil,
		"absent":     {},
		"empty":      {"source_outcome": ""},
		"wrong type": {"source_outcome": []byte("success")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := specialistEffect{before: before}
			called := false
			err := new(Executor).runIndexRecovery(t.Context(), s, 91, "keep new", true,
				func() error {
					called = true
					return nil
				})
			if called || !errors.Is(err, errTargetChanged) {
				t.Fatalf("malformed recovery ran = %t, refusal = %v", called, err)
			}
		})
	}
}
