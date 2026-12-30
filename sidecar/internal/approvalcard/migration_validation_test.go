package approvalcard

import (
	"strings"
	"testing"
)

func TestMigrationValidationReviewShowsActualLockAndLimit(t *testing.T) {
	const sql = `ALTER TABLE "public"."g7_orders" VALIDATE CONSTRAINT "nn"`
	a := queued(8, "alter_table", sql, "", "high")
	a.ProposedVia = "migration_validation"
	a.PreconditionHash = strings.Repeat("a", 64)
	a.IdentityKey = "validate_not_null:" + a.PreconditionHash
	card := Assemble(Inputs{Action: a, Contract: contractOf(t, a)})
	if card.Risk.Tier != "high" || card.Rollback.Class != "forward_fix_only" ||
		card.Rollback.SQL != "" || card.Rollback.Note == "" {
		t.Fatalf("risk=%+v rollback=%+v", card.Risk, card.Rollback)
	}
	for _, part := range []string{"SHARE UPDATE EXCLUSIVE", "scan", "1.2"} {
		if !strings.Contains(card.Risk.Lock, part) {
			t.Errorf("missing %q in %q", part, card.Risk.Lock)
		}
	}
	a.ProposedVia, a.PreconditionHash, a.IdentityKey = "", "", ""
	other := Assemble(Inputs{Action: a, Contract: contractOf(t, a)})
	if !strings.Contains(other.Risk.Lock, "ACCESS EXCLUSIVE") || other.CardHash == card.CardHash {
		t.Fatalf("ordinary ALTER must retain its own risk and approval, got %+v", other)
	}
}
