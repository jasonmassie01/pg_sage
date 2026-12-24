package schema

import (
	"strings"
	"testing"
)

// Existing facts keep the exact source they had when the operator evaluated them.
func TestAgentFactMigration(t *testing.T) {
	step := pinnedMigration(t, 227, "ddlFactsAgentSource")
	for _, v := range []string{"'operator'", "'model'", "'detector'", "'agent'"} {
		if !strings.Contains(step.sql, v) {
			t.Fatalf("lost source %s", v)
		}
	}
}
