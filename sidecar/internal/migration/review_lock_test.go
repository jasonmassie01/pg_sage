package migration

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// No live SQL here. TestLockVerdictAgainstServer checks the retained locks separately.
func TestLockVerdictSharedAcrossMajors(t *testing.T) {
	cases := []struct {
		suffix, level string
	}{
		{"ADD COLUMN c integer", lockAccessExclusive},
		{"ADD b boolean DEFAULT false NOT NULL", lockAccessExclusive},
		{"ADD CONSTRAINT ck CHECK (v > 0) NOT VALID", lockAccessExclusive},
		{"ADD FOREIGN KEY (v) REFERENCES app.p (v) NOT VALID", lockShareRowExclusive},
		{"ADD CONSTRAINT uq UNIQUE USING INDEX prior", lockAccessExclusive},
		{"ALTER COLUMN v DROP DEFAULT", lockAccessExclusive},
		{"VALIDATE CONSTRAINT ck", lockShareUpdateExclusive},
		{"ALTER COLUMN v SET STATISTICS 20", lockShareUpdateExclusive},
		{"DISABLE TRIGGER USER", lockShareRowExclusive},
		{"ALTER COLUMN v SET STATISTICS 20, ADD c int", lockAccessExclusive},
		{"ADD c int, ALTER COLUMN v SET STATISTICS 20", lockAccessExclusive},
	}
	for _, v := range []int{14, 15, 16, 17, 18} {
		for _, tc := range cases {
			sql := "ALTER TABLE app.orders " + tc.suffix
			r := mustReview(t, nil, sql, ReviewOptions{PGVersion: v})
			if r.ExitCode() == 0 || len(r.Statements) != 1 {
				t.Errorf("PG%d %q got %+v, need a lock review", v, sql, r)
				continue
			}
			if parserAvailable {
				checkLockReceipt(t, r.Statements[0], tc.level)
			}
		}
	}
}

func checkLockReceipt(t *testing.T, st StatementReview, mode string) {
	t.Helper()
	if st.Status != StatementKnown || st.Verdict != VerdictReview || len(st.Hazards) != 1 {
		t.Errorf("want known and one reviewable lock: %+v", st)
		return
	}
	h := st.Hazards[0]
	if h.LockLevel != mode || h.Table != "app.orders" || h.RequiresRewrite ||
		h.Description == "" || h.SafeAlternative == "" || h.RiskScore <= 0 ||
		st.LockTimeoutMissing != (mode == lockAccessExclusive) {
		t.Errorf("expected a %s lock without a rewrite, got %+v", mode, st)
	}
}

func TestLockVerdictNoBlanketDowngrade(t *testing.T) {
	for _, sql := range []string{"CREATE TABLE s.new_table (id integer)", "CREATE SCHEMA s"} {
		r := mustReview(t, nil, sql, ReviewOptions{})
		if r.ExitCode() != 0 || len(r.Statements) != 1 || len(r.Statements[0].Hazards) > 0 {
			t.Errorf("new object with no parent lock: %q gave %+v", sql, r)
		}
	}
	for _, sql := range []string{"ALTER TABLE t ADD COLUMN", "ALTER TABLE t ADD c custom_type",
		"ALTER TABLE t ADD c int; ALTER TABLE t UNKNOWN", "ALTER TABLE t ADD c int /*"} {
		r := mustReview(t, nil, sql, ReviewOptions{})
		if r.ExitCode() == 0 {
			t.Errorf("uncertain input cleared: %q", sql)
		}
	}
	if _, err := Review(context.Background(), nil, "", ReviewOptions{}); !errors.Is(err,
		ErrInvalidMigration) {
		t.Errorf("empty input should return ErrInvalidMigration, got %v", err)
	}
}

func TestLockVerdictDegradedRejectsLockingAdditions(t *testing.T) {
	for _, sql := range []string{"ALTER TABLE app.t ADD c int",
		"ALTER TABLE t ADD COLUMN d text DEFAULT 'x'", "ALTER TABLE t ADD b int, ADD c int"} {
		got := classifyText(sql, 140000, regexStatement)
		if len(got.Statements) != 1 {
			t.Fatalf("%q disappeared while classifying", sql)
		}
		st := got.Statements[0]
		if st.Status == StatementKnown && !hasRule(st.Classifications, "ddl_missing_lock_timeout") {
			t.Errorf("degraded review missed the lock for %q: %+v", sql, st)
		}
	}
}

func TestLockVerdictMissingWaitBounds(t *testing.T) {
	t.Parallel()
	const ddl = "ALTER TABLE app.orders ADD c integer"
	tests := []struct {
		prefix  string
		missing bool
	}{
		{"", true},
		{"SET lock_timeout = '0'; ", true},
		{"SET lock_timeout TO DEFAULT; ", true},
		{"SET LOCAL lock_timeout = '1s'; ", true},
		{"SET lock_timeout = 10; RESET lock_timeout; ", true},
		{"SET lock_timeout = 10; RESET ALL; ", true},
		{"BEGIN; SET LOCAL lock_timeout TO '1s'; COMMIT; ", true},
		{"BEGIN; SET lock_timeout = '2s'; ROLLBACK; ", true},
		{"SET lock_timeout = '1s'; SET lock_timeout = 0; ", true},
		{"SET lock_timeout = 'not-a-time'; ", true},
		{"SET lock_timeout TO '500ms'; ", false},
		{"SET SESSION lock_timeout = 100; ", false},
		{"BEGIN; SET LOCAL lock_timeout TO '1s'; ", false},
	}
	for _, tc := range tests {
		r := mustReview(t, nil, tc.prefix+ddl, ReviewOptions{})
		s := r.Statements[len(r.Statements)-1]
		if r.ExitCode() == 0 || s.Verdict == VerdictSafe ||
			(parserAvailable && s.LockTimeoutMissing != tc.missing) {
			t.Errorf("after %q want missing=%t, got %+v", tc.prefix, tc.missing, s)
		}
		for _, s := range r.Statements {
			if strings.Contains(s.Statement, "not-a-time") {
				t.Error("timeout literal escaped sanitization")
			}
		}
	}
}
