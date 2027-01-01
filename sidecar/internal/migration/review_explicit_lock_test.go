package migration

import (
	"strings"
	"testing"
)

// Parallel static review. TestReviewRefreshLiveLocks measures the same two
// relations on the server. No shared reader state or external callers here.
func TestReviewRefreshExplicitLocks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sql, mode, last string
	}{
		{"LOCK TABLE app.orders, app.lines IN ACCESS EXCLUSIVE MODE", lockAccessExclusive,
			"app.lines"},
		{"LOCK app.orders, app.lines", lockAccessExclusive, "app.lines"},
		{`LOCK TABLE ONLY app.orders, app."a,b"* IN SHARE ROW EXCLUSIVE MODE`,
			lockShareRowExclusive, "app.a,b"},
		{"LOCK app.orders, app.lines IN ACCESS SHARE MODE", "ACCESS SHARE", "app.lines"},
	} {
		for _, prefix := range []string{"BEGIN;", "BEGIN; SET LOCAL lock_timeout = 100;"} {
			st := readerSafetyLast(t, prefix+tc.sql, 19)
			missing := prefix == "BEGIN;" && tc.mode == lockAccessExclusive
			if len(st.Hazards) != 2 || st.LockTimeoutMissing != missing || st.Verdict == VerdictSafe {
				t.Errorf("two named locks, missing timeout %v: %+v", missing, st)
				continue
			}
			for i, name := range []string{"app.orders", tc.last} {
				h := st.Hazards[i]
				if h.RuleID != "ddl_lock_table" || h.Table != name || h.LockLevel != tc.mode ||
					h.RequiresRewrite || h.Description == "" || h.Verdict == VerdictSafe {
					t.Errorf("lock %d on %s in %s: %+v", i, name, tc.sql, h)
				}
			}
			if !parserAvailable && (st.Status != StatementUnrecognized || st.GuardedRewrite != "") {
				t.Errorf("a portable lock estimate cannot validate syntax: %+v", st)
			}
		}
	}
}

func TestReviewRefreshLockLimits(t *testing.T) {
	t.Parallel()
	const eight = "BEGIN; LOCK app.a, app.b, app.c, app.d, app.e, app.f, app.g, app.h"
	st := readerSafetyLast(t, eight, 19)
	if len(st.Hazards) != 8 || st.Hazards[7].Table != "app.h" || !st.LockTimeoutMissing {
		t.Errorf("eight targets: %+v", st)
	}
	st = readerSafetyLast(t, eight+", app.i", 19)
	if st.Verdict == VerdictSafe || st.GuardedRewrite != "" || len(st.Hazards) > 8 ||
		!strings.Contains(st.Note, "8") || !strings.Contains(strings.ToLower(st.Note), "lock") {
		t.Errorf("explain an incomplete list and bound the live checks: %+v", st)
	}
	for _, stmt := range []string{"LOCK TABLE", "LOCK TABLE app.orders,",
		"LOCK TABLE app.orders IN SIDEWAYS MODE", "LOCK TABLE app.orders, app. IN SHARE MODE"} {
		st := readerSafetyLast(t, "BEGIN;"+stmt, 19)
		if st.Status != StatementUnrecognized || st.Verdict == VerdictSafe ||
			st.GuardedRewrite != "" {
			t.Errorf("malformed explicit lock: %+v", st)
		}
	}
}

func TestReviewRefreshTriggerLock(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"DISABLE TRIGGER USER", "ENABLE TRIGGER ALL",
		"ENABLE ALWAYS TRIGGER audit", "ENABLE REPLICA TRIGGER \"Audit Log\""} {
		st := readerSafetyLast(t, "ALTER TABLE app.orders "+action, 19)
		if len(st.Hazards) != 1 || st.Hazards[0].LockLevel != lockShareRowExclusive ||
			st.Hazards[0].Table != "app.orders" || st.Hazards[0].RequiresRewrite ||
			st.Verdict != VerdictReview || st.LockTimeoutMissing {
			t.Errorf("writer exclusion on %s: %+v", action, st)
		}
	}
	st := readerSafetyLast(t, "ALTER TABLE app.orders DISABLE TRIGGER USER, ADD c int", 19)
	if len(st.Hazards) == 0 || st.Hazards[0].LockLevel != lockAccessExclusive ||
		!st.LockTimeoutMissing {
		t.Errorf("stronger companion lock missing: %+v", st)
	}
}
