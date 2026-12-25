package schema

import (
	"strings"
	"testing"
)

func TestCheckupReasonPreservesExistingReceipts(t *testing.T) {
	s := pinnedMigration(t, 231, "ddlCheckReason")
	if !strings.Contains(s.sql, "ALTER TABLE sage.review_producer_receipt") ||
		!strings.Contains(s.sql, "ADD COLUMN IF NOT EXISTS reason text NOT NULL DEFAULT ''") {
		t.Fatalf("checkup upgrade would lose existing evidence: %s", s.sql)
	}
}
