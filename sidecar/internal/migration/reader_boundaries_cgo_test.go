//go:build cgo

package migration

import (
	"strings"
	"testing"
)

func TestReader19ConstraintEdges(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"CREATE TABLE c (id int CHECK (id>0) NOT ENFORCED)",
		"CREATE TABLE c (id int, CONSTRAINT p CHECK (id>0) NOT ENFORCED)",
		"ALTER TABLE t ADD value int CHECK (value>0) NOT ENFORCED",
		"ALTER TABLE t ADD CONSTRAINT c CHECK (id>0) NOT ENFORCED, ADD col int",
	} {
		for _, major := range []int{17, 18, 19} {
			r := mustReview(t, nil, sql, ReviewOptions{PGVersion: major})
			st := r.Statements[0]
			if r.ExitCode() == 0 || st.GuardedRewrite != "" {
				t.Errorf("server %d: no automatic approval or rewrite for %q: %+v", major, sql, st)
			}
			if major == 17 && st.Status != StatementUnrecognized {
				t.Errorf("server %d recognizes incompatible syntax %s", major, sql)
			}
			if major >= 18 && !hasDisabledFinding(st) {
				t.Errorf("server %d: disabling enforcement lost: %+v", major, st)
			}
		}
	}
}

func hasDisabledFinding(st StatementReview) bool {
	for _, h := range st.Hazards {
		if h.RuleID == "ddl_constraint_disabled" && strings.Contains(h.SafeAlternative, "existing") {
			return true
		}
	}
	return false
}

func TestReader19EarlierGrammar(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"CREATE TABLE c (id int, c int GENERATED ALWAYS AS (id+1))",
		"CREATE TABLE c (id int, CONSTRAINT nn NOT NULL id)",
		"CREATE TABLE c (id int, v daterange, UNIQUE(id, v WITHOUT OVERLAPS))",
		"CREATE TABLE c (id int CHECK (id>0) ENFORCED)",
		"ALTER TABLE t ALTER CONSTRAINT ck ENFORCED",
		"ALTER TABLE t ADD c int GENERATED ALWAYS AS (id+2)",
	} {
		if _, ok := astStatement(sql, 170000); ok {
			t.Errorf("v17 recognized %q", sql)
		}
	}
	const stored = "ALTER TABLE t ADD c int GENERATED ALWAYS AS (id+1) STORED"
	for _, v := range []int{14, 17, 18, 19} {
		rows, ok := astStatement(stored, v)
		c := findRule(rows, "ddl_add_column_volatile_default")
		if !ok || c == nil || !c.RequiresRewrite {
			t.Errorf("v%d lost the stored-column rewrite: %+v", v, rows)
		}
	}
}
