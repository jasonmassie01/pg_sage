package schema

import (
	"strings"
	"testing"
)

// The initial default applies to existing keys once. A later boot cannot widen them.
func TestMCPToolsetsUpgrade(t *testing.T) {
	sql := pinnedMigration(t, 226, "ddlMCPToolsets").sql
	if !strings.Contains(sql, "IF NOT EXISTS toolsets") ||
		!strings.Contains(sql, "'{core,dba,incidents,ask}'") ||
		!strings.Contains(sql, "SET DEFAULT '{core}'") || strings.Contains(sql, "UPDATE") {
		t.Fatalf("unsafe default on upgrade: %s", sql)
	}
}
