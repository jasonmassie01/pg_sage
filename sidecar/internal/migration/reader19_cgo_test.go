//go:build cgo

package migration

import (
	"context"
	"strings"
	"testing"
)

type shape19 struct {
	sql     string
	rule    string
	lock    string
	table   string
	rewrite bool
}

func TestReader19Repack(t *testing.T) {
	t.Parallel()
	for _, tc := range []shape19{
		{"REPACK app.t", "ddl_repack", "ACCESS EXCLUSIVE", "app.t", true},
		{`REPACK (CONCURRENTLY) "App"."Two  words"`,
			"ddl_repack_concurrent", "ACCESS EXCLUSIVE", "App.Two  words", true},
		{"REPACK (CONCURRENTLY off, VERBOSE true) t USING INDEX i",
			"ddl_repack", "ACCESS EXCLUSIVE", "t", true},
		{"REPACK (ANALYZE, CONCURRENTLY true) app.t(id, quantity)",
			"ddl_repack_concurrent", "ACCESS EXCLUSIVE", "app.t", true},
		{"REPACK /* rebuild */ (CONCURRENTLY,VERBOSE) app.t",
			"ddl_repack_concurrent", "ACCESS EXCLUSIVE", "app.t", true},
		{"REPACK", "ddl_repack_database", "ACCESS EXCLUSIVE", "", true},
		{"REPACK USING INDEX", "ddl_repack_database", "ACCESS EXCLUSIVE", "", true},
	} {
		checkShape19(t, tc)
	}
}

func TestReader19CopyGrantAndConflict(t *testing.T) {
	t.Parallel()
	for _, tc := range []shape19{
		{"INSERT INTO app.t(id) VALUES(1) ON CONFLICT(id) DO SELECT RETURNING id",
			"dml_conflict_select", "ROW EXCLUSIVE", "app.t", false},
		{"INSERT INTO t VALUES (1) ON CONFLICT ON CONSTRAINT pk DO SELECT " +
			"FOR KEY SHARE WHERE t.id>0 RETURNING *", "dml_conflict_select", "ROW EXCLUSIVE", "t", false},
		{"INSERT INTO t VALUES (1) ON CONFLICT DO NOTHING RETURNING *",
			"dml_conflict_nothing", "ROW EXCLUSIVE", "t", false},
		{"COPY t FROM STDIN WITH (FORMAT csv,HEADER 2,ON_ERROR set_null)",
			"copy_input", "ROW EXCLUSIVE", "t", false},
		{"COPY app.t TO STDOUT WITH (FORMAT json, FORCE_ARRAY true)",
			"copy_output", "ACCESS SHARE", "app.t", false},
		{"COPY (SELECT id FROM app.t WHERE id<3) TO STDOUT WITH (FORMAT json)",
			"copy_output", "ACCESS SHARE", "", false},
		{"COPY (SELECT id FROM t) TO STDOUT WITH (FORMAT csv)",
			"copy_output", "ACCESS SHARE", "", false},
		{"GRANT SELECT(v) ON TABLE app.t TO CURRENT_USER GRANTED BY CURRENT_USER",
			"acl_change", "ACCESS SHARE", "app.t", false},
		{"REVOKE UPDATE ON TABLE t FROM r GRANTED BY j",
			"acl_change", "ACCESS SHARE", "t", false},
	} {
		checkShape19(t, tc)
	}
}

func TestReader19Enforcement(t *testing.T) {
	t.Parallel()
	for _, tc := range []shape19{
		{"ALTER TABLE app.t ADD CONSTRAINT ck CHECK (v>0) NOT ENFORCED",
			"ddl_constraint_disabled", "ACCESS EXCLUSIVE", "app.t", false},
		{"ALTER TABLE t ALTER CONSTRAINT ck NOT ENFORCED",
			"ddl_constraint_disabled", "ACCESS EXCLUSIVE", "t", false},
		{"ALTER TABLE t ALTER CONSTRAINT ck ENFORCED",
			"ddl_constraint_enforce", "ACCESS EXCLUSIVE", "t", false},
		{"ALTER TABLE t ADD COLUMN c int GENERATED ALWAYS AS (a+2) VIRTUAL",
			"ddl_alter_table_lock", "ACCESS EXCLUSIVE", "t", false},
		{"ALTER TABLE t ADD CONSTRAINT nn NOT NULL v NOT VALID",
			"ddl_alter_table_lock", "ACCESS EXCLUSIVE", "t", false},
	} {
		checkShape19(t, tc)
	}
}

func checkShape19(t *testing.T, tc shape19) {
	t.Helper()
	res, err := ClassifyStatements(context.Background(), nil, tc.sql, 190000)
	if err != nil || len(res.Statements) != 1 || res.Unrecognized() != 0 {
		t.Errorf("%s unrecognized: %+v %v", tc.sql, res, err)
		return
	}
	c := findRule(res.All(), tc.rule)
	if c == nil || c.LockLevel != tc.lock || c.RequiresRewrite != tc.rewrite ||
		qualifiedTable(c.SchemaName, c.TableName) != tc.table || c.SafeAlternative == "" {
		t.Errorf("%s got %+v want %+v", tc.sql, res.All(), tc)
	}
	r := mustReview(t, nil, tc.sql, ReviewOptions{PGVersion: 19})
	st := r.Statements[0]
	if st.Verdict == VerdictSafe || (st.LockTimeoutMissing != (tc.lock == "ACCESS EXCLUSIVE")) {
		t.Errorf("unexpected safety verdict: %+v", st)
	}
	if strings.HasPrefix(tc.rule, "ddl_repack") || strings.HasPrefix(tc.rule, "ddl_constraint_") {
		if st.GuardedRewrite != "" {
			t.Errorf("unsafe operation must stay manual: %s", st.GuardedRewrite)
		}
	}
}

func TestReader19RejectedShapes(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"REPACK () t", "REPACK (CONCURRENTLY)", "REPACK (CONCURRENTLY maybe) t",
		"REPACK (CONCURRENTLY, concurrently false) t", "REPACK (ANALYZE off) t(c)",
		"REPACK t trailing", "REPACK t(x)", "REPACK (VERBOSE true,) app.t",
		"REPACK (CONCURRENTLY) t USING INDEX i extra", "REPACK (ANALYZE)",
		"REPACK (PARALLEL 4) t", "REPACK (CONCURRENTLY) t, other", "REPACK t /*",
		"INSERT INTO t VALUES(1) ON CONFLICT DO SELECT RETURNING *",
		"INSERT INTO t VALUES(1) ON CONFLICT(id) DO SELECT",
		"INSERT INTO t VALUES(1) ON CONFLICT(id) DO SELECT FOR UPDATE RETURNING",
		"INSERT INTO t VALUES(1) ON CONFLICT(id) DO SELECT WHERE RETURNING id",
		"INSERT INTO t VALUES(1) ON CONFLICT(id) DO SELECT x RETURNING id",
		"COPY t TO STDOUT WITH (FORMAT csv,FORCE_ARRAY true)",
		"COPY t FROM STDIN WITH (FORMAT json)",
		"COPY t FROM STDIN WITH (HEADER -1)",
		"COPY t TO STDOUT WITH (FORMAT json, FORMAT csv)",
		"COPY t TO STDOUT WITH (TYPO true)", "COPY t TO PROGRAM 'SAMPLE_TEXT'",
		"COPY t FROM STDIN WITH (ON_ERROR set_null) WHERE ctid IS NULL",
	} {
		c, err := ClassifyStatements(context.Background(), nil, sql, 190000)
		if err != nil || len(c.Statements) != 1 || (!c.Untokenizable && c.Unrecognized() == 0) {
			t.Errorf("partial or invalid shape classified: %q %+v %v", sql, c, err)
		}
		r := mustReview(t, nil, sql, ReviewOptions{PGVersion: 19})
		if r.ExitCode() == 0 || r.Statements[0].GuardedRewrite != "" {
			t.Errorf("invalid input green or rewritten: %+v", r)
		}
	}
}

func TestReader19VersionIsolation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from int
		sql  string
	}{
		{19, "REPACK t"},
		{19, "COPY t TO STDOUT WITH (FORMAT json)"},
		{19, "COPY t FROM STDIN WITH (HEADER 2, ON_ERROR set_null)"},
		{19, "INSERT INTO t VALUES(1) ON CONFLICT(id) DO SELECT RETURNING id"},
		{18, "ALTER TABLE t ADD CONSTRAINT nn NOT NULL id NOT VALID"},
		{18, "ALTER TABLE t ADD c int GENERATED ALWAYS AS (id+2) VIRTUAL"},
		{18, "ALTER TABLE t ADD CONSTRAINT ck CHECK (id>0) NOT ENFORCED"},
		{18, "CREATE TABLE z(id int, c int GENERATED ALWAYS AS (id+2) VIRTUAL)"},
	} {
		for major := 14; major < tc.from; major++ {
			c, err := ClassifyStatements(context.Background(), nil, tc.sql, major)
			if err != nil || c.Unrecognized() != 1 {
				t.Errorf("older target %d knows %s: %+v %v", major, tc.sql, c, err)
			}
		}
	}
}

// Public connected review is read-only. The relation must remain unchanged.
func TestReader19Connected(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	var before, after string
	const state = `SELECT count(*)::text || '/' || sum(id)::text || '/' ||
		pg_relation_filenode('review_db.t')::text FROM review_db.t`
	if err := q.QueryRow(ctx, state).Scan(&before); err != nil {
		t.Fatal(err)
	}
	rep, err := Review(ctx, q, "REPACK (CONCURRENTLY) review_db.t", ReviewOptions{})
	if err != nil || len(rep.Statements) != 1 || rep.Verdict == VerdictSafe {
		t.Fatalf("connected review: %+v %v", rep, err)
	}
	s := rep.Statements[0]
	if rep.PGVersion >= 190000 {
		if s.Status != StatementKnown || len(s.Hazards) != 1 ||
			s.Hazards[0].LiveRows != 20000 || !s.Hazards[0].RequiresRewrite {
			t.Errorf("wrong measured rebuild: %+v", s)
		}
	} else if s.Status != StatementUnrecognized {
		t.Errorf("old server recognized REPACK: %d %+v", rep.PGVersion, s)
	}
	if err := q.QueryRow(ctx, state).Scan(&after); err != nil || before != after ||
		!strings.HasPrefix(after, "20000/200010000/") {
		t.Errorf("lint changed the relation: before=%q after=%q err=%v", before, after, err)
	}
}
