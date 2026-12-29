package decide

import "testing"

// No concurrent access tests: ClassifyDDL is stateless. Real retained locks are tested
// in migration.TestLockVerdictAgainstServer.
func TestLockVerdictAuthorization(t *testing.T) {
	for _, sql := range []string{
		"ALTER TABLE app.orders ADD COLUMN extra integer",
		"SET lock_timeout = '1s'; ALTER TABLE t ADD c text DEFAULT 'new'",
		"ALTER TABLE t ADD c int, ADD d bool",
	} {
		if got := ClassifyDDL(sql); got != CapDDLLocking {
			t.Errorf("%q received %v, want locking", sql, got)
		}
	}
	if got := ClassifyDDL("CREATE TABLE app.new_table (id integer)"); got != CapDDLAdditive {
		t.Errorf("independent new table received %v, want additive", got)
	}
	if got := ClassifyDDL("ALTER TABLE t ADD c int; DROP TABLE t"); got != CapDDLDestructive {
		t.Errorf("destructive batch lowered to %v", got)
	}
}
