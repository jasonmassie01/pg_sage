//go:build cgo

package migration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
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

func TestLockGuardAdvisor(t *testing.T) {
	a := NewAdvisor(nil, &config.MigrationConfig{Enabled: true},
		190000, "db", func(string, string, ...any) {}, nil)
	for _, tt := range []struct {
		prefix  string
		missing bool
	}{
		{"SET lock_timeout = '500ms';", false},
		{"SET lock_timeout = '0';", true},
		{"SET lock_timeout = 1; RESET ALL;", true},
	} {
		inc, risk, err := a.AnalyzeRisk(context.Background(), tt.prefix+" VACUUM FULL public.users")
		if err != nil || inc == nil || risk == nil || risk.RuleID != "ddl_vacuum_full" {
			t.Fatalf("unclassified: %+v, %v", risk, err)
		}
		annotated := false
		for _, link := range inc.CausalChain {
			annotated = annotated || link.Signal == lockTimeoutRuleID
		}
		if annotated != tt.missing {
			t.Errorf("%s missing wait bound = %t, want %t", tt.prefix, annotated, tt.missing)
		}
	}
}

func TestLockGuardKeepsExactIdentifier(t *testing.T) {
	const ddl = `ALTER TABLE "My  data"."tax  rates" ADD COLUMN "local  tax" numeric`
	r := mustReview(t, nil, ddl, ReviewOptions{})
	s := r.Statements[0]
	if s.Verdict != VerdictReview || !strings.HasSuffix(s.GuardedRewrite, "\n"+ddl+";") {
		t.Fatalf("guard must apply to the exact object reviewed: %+v", s)
	}
}

func TestLockGuardRegexFallback(t *testing.T) {
	rc := NewRegexClassifier()
	for _, tt := range []struct {
		sub, rule, level string
	}{
		{"ADD COLUMN v text", "ddl_alter_table_lock", "ACCESS EXCLUSIVE"},
		{"ALTER v DROP NOT NULL", "ddl_alter_table_lock", "ACCESS EXCLUSIVE"},
		{"ADD CHECK (id > 0) NOT VALID", "ddl_alter_table_lock", "ACCESS EXCLUSIVE"},
		{"ADD FOREIGN KEY (id) REFERENCES u NOT VALID", "ddl_alter_writer_lock", "SHARE ROW EXCLUSIVE"},
		{"ADD UNIQUE USING INDEX uq", "ddl_alter_table_lock", "ACCESS EXCLUSIVE"},
	} {
		cs := rc.Classify("ALTER TABLE app.t "+tt.sub, 190000)
		c := findRule(cs, tt.rule)
		if c == nil || c.LockLevel != tt.level || c.TableName != "t" || c.SchemaName != "app" {
			t.Errorf("degraded lock classification for %q: %+v", tt.sub, cs)
		}
	}
}
