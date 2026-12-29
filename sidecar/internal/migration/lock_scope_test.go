package migration

import (
	"strings"
	"testing"
)

// These tests exercise the shared classifier and lint. The database test uses the
// real server separately. Parallel cases must not leak scope into sibling reviews.
func TestLockScopeConditionalAdd(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"ALTER TABLE app . orders ADD COLUMN IF NOT EXISTS tax double precision DEFAULT random()",
		"ALTER TABLE app/**/.orders ADD IF NOT EXISTS tax integer NOT NULL",
		`ALTER TABLE ONLY "app" . "orders" ADD COLUMN IF NOT EXISTS "Tax" int NOT NULL`,
		"ALTER TABLE app. orders ADD COLUMN IF NOT EXISTS tax int DEFAULT random()",
		"ALTER TABLE app.orders ADD COLUMN IF NOT EXISTS tax int NOT NULL",
	} {
		s := scopeReview(t, nil, sql)
		if s.GuardedRewrite != "" || !s.LockTimeoutMissing || len(s.Hazards) == 0 ||
			s.Hazards[0].Table != "app.orders" || s.Hazards[0].LockLevel != lockAccessExclusive {
			t.Errorf("conditional addition lost its actual target or guard: %+v", s)
		}
	}
	const plain = `ALTER TABLE app . "Orders" ADD COLUMN "IF" double precision DEFAULT random()`
	s := scopeReview(t, nil, plain)
	if !strings.Contains(s.GuardedRewrite, `ALTER COLUMN "IF" SET DEFAULT random();`) ||
		!strings.Contains(s.GuardedRewrite, `app . "Orders" ADD COLUMN "IF" double precision;`) {
		t.Errorf("quoted ordinary column must keep its identity: %+v", s)
	}
}

func scopeReview(t *testing.T, q *statsQuerier, sql string) StatementReview {
	t.Helper()
	rep := mustReview(t, q, sql, ReviewOptions{})
	if len(rep.Statements) == 0 {
		t.Fatalf("missing statement in %q", sql)
	}
	return rep.Statements[len(rep.Statements)-1]
}

func TestLockScopeDependencies(t *testing.T) {
	t.Parallel()
	const fk = "ALTER TABLE app.child ADD CONSTRAINT fk FOREIGN KEY (pid) REFERENCES "
	const path = "SET search_path = tenant;"
	for _, sql := range []string{
		path + fk + "parent(id)",
		path + fk + `"app.parent"(id)`,
		path + "CREATE INDEX ix ON app.orders (lower(code))",
		path + "ALTER TABLE app.orders ADD c double precision DEFAULT random()",
		"RESET ALL; ALTER TABLE orders ADD c int",
		"DISCARD ALL; CREATE INDEX ix ON orders(id)",
		"BEGIN; SET LOCAL search_path = tenant; " + fk + "parent(id)",
	} {
		s := scopeReview(t, nil, sql)
		if s.Verdict == VerdictSafe || s.GuardedRewrite != "" || s.Note == "" {
			t.Errorf("standalone SQL could change the binding in %q: %+v", sql, s)
		}
		for _, h := range s.Hazards {
			if strings.HasPrefix(h.SafeAlternative, "CREATE INDEX") {
				t.Errorf("standalone SQL also escaped in a hazard: %+v", h)
			}
		}
	}
	for _, tc := range []struct{ sql, want string }{
		{path + fk + "app.parent(id)", "VALIDATE CONSTRAINT fk;"},
		{path + "ALTER TABLE app.orders ADD c int", "ALTER TABLE app.orders ADD c int;"},
		{path + "CREATE INDEX ix ON app.orders(id)", "INDEX CONCURRENTLY ix ON app.orders"},
		{"BEGIN; SET LOCAL search_path=tenant; COMMIT;" + fk + "parent(id)",
			"VALIDATE CONSTRAINT fk;"},
	} {
		s := scopeReview(t, nil, tc.sql)
		if !strings.Contains(s.GuardedRewrite, tc.want) || s.Verdict == VerdictSafe {
			t.Errorf("independent rewrite should survive %q: %+v", tc.sql, s)
		}
	}
}

func TestLockScopeCommentLines(t *testing.T) {
	t.Parallel()
	for _, eol := range []string{"\r", "\n", "\r\n"} {
		for _, sql := range []string{
			`ALTER TABLE app.orders ADD COLUMN "Net` + eol + `Amount" integer NOT NULL`,
			`ALTER TABLE app."Net` + eol + `Amount" ADD c int DEFAULT random()`,
			`ALTER TABLE app.orders ADD "Net` + eol + `Amount" int DEFAULT random()`,
		} {
			s := scopeReview(t, nil, sql)
			if s.GuardedRewrite != "" || !s.LockTimeoutMissing || s.Verdict == VerdictSafe {
				t.Errorf("unsafe physical lines for %q: %+v", sql, s)
			}
		}
	}
	const normal = `ALTER TABLE app.orders ADD COLUMN "Net  ""Amount" integer NOT NULL`
	s := scopeReview(t, nil, normal)
	if !strings.Contains(s.GuardedRewrite, `-- UPDATE app.orders SET "Net  ""Amount" =`) {
		t.Errorf("lost the escaped quote or spaces: %+v", s)
	}
}

func TestLockScopeQuotedMetadata(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		`ALTER TABLE app.t ADD COLUMN "add foreign key" integer`,
		`ALTER TABLE app . t ADD COLUMN "add foreign key" integer`,
		`ALTER TABLE app.t ADD COLUMN "add foreign key not valid" int`,
		`ALTER TABLE app.t ADD COLUMN "add check" int`,
		`ALTER TABLE app.t ADD COLUMN "a ""add foreign key"" b" int`,
	} {
		for _, classify := range []statementClassifier{regexStatement, defaultStatementClassifier()} {
			cs := classifyText(sql, 170000, classify).All()
			c := findRule(cs, "ddl_alter_table_lock")
			if len(cs) != 2 || c == nil || c.SchemaName != "app" || c.TableName != "t" ||
				c.LockLevel != lockAccessExclusive || !hasRule(cs, lockTimeoutRuleID) {
				t.Errorf("quoted words changed the lock or target of %q: %+v", sql, cs)
			}
		}
	}
	const fk = `ALTER TABLE app.t ADD CONSTRAINT "add check" FOREIGN KEY (k) ` +
		`REFERENCES app.p NOT VALID`
	cs := NewRegexClassifier().Classify(fk, 170000)
	if len(cs) != 1 || cs[0].LockLevel != lockShareRowExclusive {
		t.Errorf("genuine deferred FK lost its writer lock: %+v", cs)
	}
}

func TestLockScopeLocalWait(t *testing.T) {
	t.Parallel()
	const session = "SET lock_timeout=500; BEGIN;"
	const local = "SET LOCAL lock_timeout TO DEFAULT;"
	for _, tc := range []struct {
		prefix  string
		missing bool
	}{
		{session + local, true},
		{session + local + "COMMIT;", false},
		{session + local + "COMMIT AND CHAIN;", false},
		{session + local + "ROLLBACK;", false},
		{session + `SET LOCAL"lock_timeout" FROM CURRENT; END;`, false},
		{session + "SET LOCAL lock_timeout='bad'; COMMIT;", false},
		{session + "RESET lock_timeout; SET LOCAL lock_timeout=1; END;", true},
		{session + "SET LOCAL lock_timeout=0; SAVEPOINT s;" +
			"SET LOCAL lock_timeout=5; ROLLBACK TO s;", true},
		{session + "SAVEPOINT ÉTAPE; SET lock_timeout=0; SAVEPOINT étape;" +
			"ROLLBACK TO ÉTAPE;", false},
		{"BEGIN; SAVEPOINT ÉTAPE; SET lock_timeout=5; SAVEPOINT étape;" +
			"ROLLBACK TO ÉTAPE;", true},
	} {
		s := scopeReview(t, &statsQuerier{rows: 10000}, tc.prefix+"ALTER TABLE app.t ADD c int")
		if s.LockTimeoutMissing != tc.missing || (s.Verdict == VerdictRisky) != tc.missing ||
			s.Verdict == VerdictSafe || len(s.Hazards) != 1 || !s.Hazards[0].SizeKnown {
			t.Errorf("after %q want missing=%v: %+v", tc.prefix, tc.missing, s)
		}
	}
}
