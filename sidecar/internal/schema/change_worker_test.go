package schema

import (
	"strings"
	"testing"
)

// Serialized under the normal schema migration lock. API tests run the DDL on PG17.
func TestMigrationChangeWorkerAppended(t *testing.T) {
	steps := migrationSteps()
	requireMigrationOrder(t, steps, 213, "ddlUsersSignIn", "ddlChangeWorker")
	for _, part := range []string{"heartbeat_at", "failure_code", "started_at", "worker",
		"action_queue_one_running", "status='approved'", "plan_step:"} {
		if !strings.Contains(steps[214].sql, part) {
			t.Fatalf("missing %q", part)
		}
	}
}
