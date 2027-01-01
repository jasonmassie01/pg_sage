package plan

import (
	"context"
	"testing"
)

// Pure lock ordering. The planner integration tests exercise real SQL.
func TestGuardAdviceStepLock(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"", "-- nothing to run", "ALTER TABLE app.t ADD qty app.qty",
		"ALTER TABLE app.t UNFAMILIAR", "SELECT 1; ALTER TABLE app.t UNFAMILIAR",
	} {
		s := Step{SQL: sql, LockLevel: "SHARE UPDATE EXCLUSIVE"}
		if got := StepLock(context.Background(), s); got != "ACCESS EXCLUSIVE" {
			t.Errorf("lock for unreadable step %q is %q", sql, got)
		}
	}
}
