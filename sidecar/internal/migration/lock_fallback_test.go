package migration

import (
	"context"
	"strings"
	"testing"
)

// Exercise the degraded path in both builds. TestLockScopeSwapServer separately
// checks the row-failure contract on PostgreSQL. No live catalog is needed here.
func TestLockFallbackDefaults(t *testing.T) {
	t.Parallel()
	const add = "ALTER TABLE app.orders ADD COLUMN stamp timestamptz DEFAULT "
	for _, tc := range []struct {
		expr           string
		known, rewrite bool
	}{
		{"now()", true, false},
		{"pg_catalog.now()", true, false},
		{`"pg_catalog"."now"()`, false, false},
		{`"now"()`, false, false},
		{`"NOW"()`, true, true},
		{`"Other".now()`, true, true},
		{"now() + random() * interval '1 hour'", true, true},
	} {
		s := classifyText(add+tc.expr, 170000, regexStatement).Statements[0]
		if (s.Status == StatementKnown) != tc.known ||
			hasRule(s.Classifications, "ddl_add_column_volatile_default") != tc.rewrite ||
			!hasRule(s.Classifications, lockTimeoutRuleID) {
			t.Errorf("wrong proof or missing lock for DEFAULT %s: %+v", tc.expr, s)
		}
	}
}

func TestLockFallbackMixedAdvice(t *testing.T) {
	t.Parallel()
	const ddl = `ALTER TABLE app.orders ADD COLUMN a int, ADD COLUMN "Ref No" text NOT NULL`
	s := classifyText(ddl, 170000, regexStatement).Statements[0]
	ra := newQuerierAssessor(nil, 10000, reviewLog(nil))
	r, err := reviewStatement(context.Background(), ra, s, true)
	if err != nil || len(r.Hazards) != 1 || !r.LockTimeoutMissing || r.Verdict == VerdictSafe ||
		r.GuardedRewrite != "" || r.Hazards[0].RuleID != ruleAddColumnNotNull ||
		!strings.Contains(r.Hazards[0].SafeAlternative, "DEFAULT") ||
		strings.Contains(r.Hazards[0].SafeAlternative, "ALTER TABLE") {
		t.Errorf("preserve prose, withhold SQL for mixed clauses: %+v, %v", r, err)
	}
}

func TestLockFallbackQuotedIndexTarget(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		`CREATE INDEX "ix ON other.fake" ON app . orders(id)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS "ix ""ON other.fake""" ON ONLY app.orders(id)`,
		`CREATE INDEX ix ON app.orders(id)`,
	} {
		cs := NewRegexClassifier().Classify(sql, 170000)
		c := findRule(cs, "ddl_index_not_concurrent")
		if c == nil || c.SchemaName != "app" || c.TableName != "orders" ||
			!strings.Contains(c.SafeAlternative, "INDEX CONCURRENTLY") {
			t.Errorf("wrong index target for %q: %+v", sql, cs)
		}
	}
}

func TestLockFallbackQuotedCommands(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		`ALTER TABLE app.orders ADD "alter v SET NOT NULL" int`,
		`ALTER TABLE app.orders ADD "drop COLUMN x" int`,
		`ALTER TABLE app.orders ADD "ADD c int DEFAULT random()" int`,
		`ALTER TABLE app.orders ADD "SET TABLESPACE elsewhere" int`,
		`ALTER TABLE app.orders ADD "attach partition child" int`,
	} {
		cs := NewRegexClassifier().Classify(sql, 170000)
		c := findRule(cs, "ddl_alter_table_lock")
		if len(cs) != 2 || c == nil || c.TableName != "orders" || c.SchemaName != "app" ||
			c.LockLevel != lockAccessExclusive || !hasRule(cs, lockTimeoutRuleID) {
			t.Errorf("treated a column name as SQL for %q: %+v", sql, cs)
		}
	}
	const alter = `ALTER TABLE app.orders ALTER COLUMN "drop COLUMN x" TYPE text`
	cs := NewRegexClassifier().Classify(alter, 170000)
	c := findRule(cs, "ddl_alter_type_rewrite")
	if len(cs) != 2 || c == nil || c.ColumnName != "drop COLUMN x" || c.TargetType != "text" {
		t.Errorf("real type change lost its exact column: %+v", cs)
	}
}
