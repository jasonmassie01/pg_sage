package migration

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// A parent can be rebound even when the child and its row evidence remain intact.
func TestLockDependencyParent(t *testing.T) {
	t.Parallel()
	const fk = `ALTER TABLE app.child ADD CONSTRAINT fk FOREIGN KEY(pid) REFERENCES app.parent(id)`
	for _, tc := range []struct {
		prefix string
		block  bool
	}{
		{"ALTER TABLE app.parent RENAME TO archived; ALTER TABLE app.other RENAME TO parent;", true},
		{"ALTER TABLE app . parent SET SCHEMA archived;", true},
		{"DROP TABLE app.parent; CREATE TABLE app.parent(id int);", true},
		{"ALTER TABLE other.parent RENAME TO archived;", false},
		{`ALTER TABLE app."Parent" RENAME TO archived;`, false},
		{"BEGIN; ALTER TABLE app.parent RENAME TO archived; ROLLBACK;", false},
	} {
		s := scopeReview(t, &statsQuerier{rows: 101}, tc.prefix+fk)
		if len(s.Hazards) != 1 || s.Hazards[0].LiveRows != 101 || !s.Hazards[0].SizeKnown ||
			s.Hazards[0].LockLevel != lockShareRowExclusive ||
			(tc.block && (s.GuardedRewrite != "" || s.Note == "")) ||
			(!tc.block && !strings.Contains(s.GuardedRewrite, "VALIDATE CONSTRAINT fk")) {
			t.Errorf("wrong reference after %q: %+v", tc.prefix, s)
		}
	}
}

func TestLockDependencyColumnNames(t *testing.T) {
	t.Parallel()
	const change = "ALTER TABLE app.t ALTER COLUMN code TYPE varchar(16)"
	for _, tc := range []struct {
		prefix  string
		rewrite bool
	}{
		{"ALTER TABLE app.t ADD COLUMN other int;", false},
		{`ALTER TABLE app.t ALTER COLUMN "Code" TYPE text;`, false},
		{`ALTER TABLE app.t RENAME COLUMN "Code" TO old;`, false},
		{"ALTER TABLE app.t RENAME COLUMN other TO code;", true},
		{"ALTER TABLE app.t DROP COLUMN code; ALTER TABLE app.t ADD COLUMN code text;", true},
		{"ALTER TABLE app.t ALTER COLUMN other TYPE text, ALTER COLUMN code TYPE text;", true},
	} {
		q := &statsQuerier{rows: 10, colType: "character varying(8)"}
		s := scopeReview(t, q, tc.prefix+change)
		if len(s.Hazards) != 1 || !s.Hazards[0].SizeKnown ||
			s.Hazards[0].RequiresRewrite != tc.rewrite || !s.LockTimeoutMissing {
			t.Errorf("after %q expected rewrite=%v: %+v", tc.prefix, tc.rewrite, s)
		}
	}
	if schemaOrPublic(" ") != " " || schemaOrPublic("") != "public" {
		t.Error("a quoted all-space schema must remain distinct from a missing schema")
	}
}

func TestLockDependencySettings(t *testing.T) {
	t.Parallel()
	const ddl = "ALTER TABLE app.t ADD c int"
	const session = "SET lock_timeout=500;"
	for _, tc := range []struct {
		prefix  string
		missing bool
	}{
		{session + `SET U&"lock\005ftimeout"=0;`, true},
		{session + `RESET U&"lock\005ftimeout";`, true},
		{session + `BEGIN; SET LOCAL U&"lock\005ftimeout"=0; COMMIT;`, false},
		{session + `SELECT pg_catalog.U&"set\005fconfig"('lock_timeout','0',false);`, true},
		{session + `ALTER TABLE app.t ADD "set_config()" int;`, false},
	} {
		s := scopeReview(t, nil, tc.prefix+ddl)
		if s.LockTimeoutMissing != tc.missing || s.Verdict == VerdictSafe {
			t.Errorf("after %q want missing=%v: %+v", tc.prefix, tc.missing, s)
		}
	}
	for _, prefix := range []string{
		`SET "role"='tenant';`,
		`SET "session_authorization"='tenant';`,
		`SET U&"search\005fpath"=tenant;`,
		"SELECT 1 AS v INTO TEMP TABLE t;",
	} {
		s := scopeReview(t, nil, prefix+"ALTER TABLE t ADD c int")
		if s.GuardedRewrite != "" || !s.LockTimeoutMissing || s.Note == "" {
			t.Errorf("uncertain namespace after %q: %+v", prefix, s)
		}
	}
}

func TestLockDependencyAdvisor(t *testing.T) {
	t.Parallel()
	const sql = "ALTER TABLE app.empty RENAME TO archived;" +
		"ALTER TABLE app.orders RENAME TO empty; ALTER TABLE app.empty ADD k int NOT NULL"
	a := NewAdvisor(nil, &config.MigrationConfig{Enabled: true}, 170000, "db",
		func(string, string, ...any) {}, nil)
	inc, risk, err := a.AnalyzeRisk(context.Background(), sql)
	if err != nil || inc == nil || risk == nil || risk.StatsKnown ||
		risk.RuleID != ruleAddColumnNotNull || risk.TableName != "empty" {
		t.Fatalf("advisor lost replacement-table risk: %+v, %v", risk, err)
	}
	for _, link := range inc.CausalChain {
		if link.Signal == "lock_analysis" {
			if !strings.Contains(link.Evidence, "unknown") || strings.Contains(link.Evidence, "rows=0") {
				t.Errorf("missing evidence became a zero measurement: %q", link.Evidence)
			}
			return
		}
	}
	t.Error("advisor lost lock evidence")
}

func TestLockDependencyTempShadow(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{
		"CREATE TEMP TABLE orders(id int);",
		"SELECT 1 AS id INTO TEMPORARY orders;",
	} {
		s := scopeReview(t, &statsQuerier{rows: 20000}, prefix+"ALTER TABLE app.orders ADD v int")
		if len(s.Hazards) != 1 || !s.Hazards[0].SizeKnown || s.Hazards[0].LiveRows != 20000 ||
			s.Verdict != VerdictRisky || !s.LockTimeoutMissing || s.GuardedRewrite == "" {
			t.Errorf("temporary table hid qualified evidence: %+v", s)
		}
	}
}
