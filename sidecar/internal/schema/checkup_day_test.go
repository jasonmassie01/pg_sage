package schema

import (
	"strings"
	"testing"
)

func TestCheckupHistoryAnchored(t *testing.T) {
	s := pinnedMigration(t, 228, "ddlCheckupDay")
	if !strings.Contains(s.sql, "PRIMARY KEY (database_name, day)") ||
		!strings.Contains(s.sql, "checked_at timestamptz") {
		t.Fatalf("missing day identity: %s", s.sql)
	}
}
