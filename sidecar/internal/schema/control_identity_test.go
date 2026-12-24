package schema

import (
	"strings"
	"testing"
)

// The fixture is a migration contract. Concurrency is covered by the
// startup binding and dual-leader lease tests in the sidecar.
func TestControlIdentityMigration(t *testing.T) {
	step := pinnedMigration(t, 221, "ddlControlIdentity")
	for _, want := range []string{"sage.control_identity", "install_id", "CHECK (id=1)",
		"gen_random_uuid()", "created_by", "page_only_at"} {
		if !strings.Contains(step.sql, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(step.sql, "INSERT INTO") {
		t.Fatal("non-control database received an identity")
	}
}
