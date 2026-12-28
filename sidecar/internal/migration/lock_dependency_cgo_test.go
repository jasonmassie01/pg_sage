//go:build cgo

package migration

import (
	"strings"
	"testing"
)

// The native parser recognizes these standalone forms. No database writes.
func TestLockDependencyIndexAndPartition(t *testing.T) {
	t.Parallel()
	const move = "ALTER INDEX app.ix RENAME TO prior; ALTER INDEX app.other RENAME TO ix;"
	const detach = "ALTER TABLE app.parent DETACH PARTITION app.p1"
	for _, sql := range []string{
		move + "DROP INDEX app.ix",
		move + "REINDEX INDEX app.ix",
		"CREATE INDEX ix ON app.orders(id); DROP INDEX app.ix",
		"ALTER TABLE app.p1 RENAME TO old; ALTER TABLE app.p2 RENAME TO p1;" + detach,
	} {
		s := scopeReview(t, nil, sql)
		if len(s.Hazards) == 0 || s.GuardedRewrite != "" || s.Note == "" || s.Verdict == VerdictSafe {
			t.Errorf("copied SQL might address a different object: %+v", s)
		}
	}
	for _, sql := range []string{
		"BEGIN;" + move + "ROLLBACK; DROP INDEX app.ix",
		move + "DROP INDEX other.ix",
		move + `DROP INDEX app."Ix"`,
	} {
		s := scopeReview(t, nil, sql)
		if !strings.Contains(s.GuardedRewrite, "DROP INDEX CONCURRENTLY") {
			t.Errorf("lost independent advice after %q: %+v", sql, s)
		}
	}
}
