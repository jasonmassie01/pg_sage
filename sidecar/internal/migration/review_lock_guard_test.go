//go:build cgo

package migration

import (
	"encoding/json"
	"strings"
	"testing"
)

// No shared state. The real client wait and rollback are checked by the lock lab.
func TestLockGuardKeepsItsPromise(t *testing.T) {
	r := mustReview(t, nil, optionalColumnDDL, ReviewOptions{})
	change := r.Statements[0]
	want := "SET lock_timeout = '500ms';\n" + optionalColumnDDL + ";"
	if change.GuardedRewrite != want || !change.LockTimeoutMissing ||
		!strings.Contains(change.Annotations[0].SafeAlternative, "500ms") {
		t.Fatalf("expected short wait for an exclusive lock: %+v", change)
	}
	again := mustReview(t, nil, change.GuardedRewrite, ReviewOptions{})
	if again.ExitCode() != 1 || again.Statements[1].LockTimeoutMissing ||
		again.Statements[1].GuardedRewrite != "" {
		t.Errorf("timeout should remove just the missing bound, got %+v", again)
	}
}

func TestLockGuardCommentedScripts(t *testing.T) {
	for _, prefix := range []string{
		"-- step 1\nSET lock_timeout = '50ms'; ",
		"/* deploy; /* nested */ */ SET /* bound */ lock_timeout = '500ms' /* wait */;",
		"BEGIN; SET LOCAL lock_timeout = '25ms'; -- change\n",
		"SET lock_timeout=50; BEGIN; SET LOCAL lock_timeout=0; COMMIT;",
	} {
		r := mustReview(t, nil, prefix+optionalColumnDDL, ReviewOptions{})
		s := r.Statements[len(r.Statements)-1]
		if s.LockTimeoutMissing || s.Verdict != VerdictReview || len(s.Hazards) != 1 {
			t.Errorf("lost positive wait bound in %q: %+v", prefix, r)
		}
	}
}

func TestLockGuardUncertainWait(t *testing.T) {
	for _, prefix := range []string{
		"SET lock_timeout = 999999999999;",
		"SET lock_timeout = '30d';",
		"SET lock_timeout = '0ms';",
		"SET lock_timeout = 'unverified;SET lock_timeout=1';",
		"SET lock_timeout = 1; DISCARD ALL;",
		"SET lock_timeout = 1; SET \"lock_timeout\" = 0;",
		"SET lock_timeout = 1; SELECT set_config('lock_timeout', '0', false);",
		"BEGIN; SAVEPOINT sp; SET lock_timeout = 20; ROLLBACK TO sp;",
	} {
		r := mustReview(t, nil, prefix+optionalColumnDDL, ReviewOptions{})
		s := r.Statements[len(r.Statements)-1]
		raw, err := json.Marshal(r)
		if err != nil || strings.Contains(string(raw), "unverified") ||
			!s.LockTimeoutMissing || s.Verdict == VerdictSafe {
			t.Errorf("ineffective wait went unnoticed or leaked a value: %+v, %v", r, err)
		}
	}
}
