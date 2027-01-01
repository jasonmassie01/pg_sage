package migration

import (
	"strings"
	"testing"
)

// These cases exercise the native and portable public reader, concurrently with
// sibling reviews. PostgreSQL lock contention and failed reads have separate tests.
func readerEightNoCopy(t *testing.T, st StatementReview) {
	t.Helper()
	if st.Verdict == VerdictSafe || st.GuardedRewrite != "" {
		t.Errorf("unsafe statement approved or rewritten: %+v", st)
	}
	for _, h := range st.Hazards {
		if strings.HasPrefix(strings.ToUpper(h.SafeAlternative), "CREATE ") {
			t.Errorf("detached SQL in alternative: %+v", h)
		}
	}
}

func TestReaderEightIndexTokens(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"concurrently$orders", "concurrentlyé", `"concurrently"`} {
		sql := "CREATE INDEX " + name + " ON app.orders(id)"
		cs, known := regexStatement(sql, 190000)
		if !known || len(cs) != 1 || cs[0].RuleID != "ddl_index_not_concurrent" ||
			cs[0].LockLevel != "SHARE" || cs[0].TableName != "orders" {
			t.Errorf("portable reader missed writer block: %q %+v", sql, cs)
		}
		if got, err := UnprovenStatements(sql); err != nil || len(got) != 1 {
			t.Errorf("accepted %q as additive: %q %v", sql, got, err)
		}
	}
	for _, sql := range []string{
		"CREATE INDEX ix ON app.orders(id) CONCURRENTLY",
		"CREATE INDEX ix ON app.orders()",
		"CREATE INDEX CONCURRENTLY",
		"CREATE INDEX CONCURRENTLY ix ON app.orders(id) trailing",
		"CREATE INDEX CONCURRENTLY ix ON app.orders(id,)",
	} {
		if _, known := regexStatement(sql, 190000); known {
			t.Errorf("portable reader accepted malformed statement %q", sql)
		}
		readerEightNoCopy(t, readerSafetyLast(t, sql, 19))
	}
	for _, sql := range []string{
		"CREATE INDEX CONCURRENTLY ix ON app.orders(id)",
		`CREATE INDEX CONCURRENTLY"ix" ON app.orders(id)`,
	} {
		if st := readerSafetyLast(t, sql, 19); st.Verdict != VerdictSafe {
			t.Errorf("lost standalone concurrent build: %+v", st)
		}
	}
}

func TestReaderEightNewTableIndex(t *testing.T) {
	t.Parallel()
	const create = `CREATE TABLE app.shipments (id bigint, "Customer" int, region int)`
	const build = "; CREATE INDEX CONCURRENTLY ix ON app.shipments"
	for _, sql := range []string{
		create + build + "(customer)",
		create + build + "(id,missing)",
		create + build + "(id) INCLUDE (missing)",
		create + " PARTITION BY RANGE(id)" + build + "(id)",
		create + "; ALTER TABLE app.shipments DROP COLUMN region" + build + "(region)",
		create + "; DROP TABLE app.shipments" + build + "(id)",
	} {
		st := readerSafetyLast(t, sql, 19)
		readerEightNoCopy(t, st)
		if st.Note == "" {
			t.Errorf("expected an explanation for the impossible build in %q", sql)
		}
	}
	for _, prefix := range []string{create, "BEGIN;" + create + ";COMMIT",
		create + ";BEGIN;DROP TABLE app.shipments;ROLLBACK"} {
		if st := readerSafetyLast(t, prefix+build+`(id,"Customer")`, 19); st.Verdict != VerdictSafe {
			t.Errorf("lost valid script-local columns: %+v", st)
		}
	}
}

func TestReaderEightViewMajor(t *testing.T) {
	t.Parallel()
	const q = "CREATE VIEW app.constants AS SELECT * FROM (SELECT 1 AS id)"
	for major := 14; major <= 19; major++ {
		if st := readerSafetyLast(t, q, major); (st.Verdict == VerdictSafe) != (major >= 16) {
			t.Errorf("wrong PG%d alias boundary: %+v", major, st)
		}
		for _, sql := range []string{q + " AS src", "CREATE VIEW app.v AS SELECT 1",
			"CREATE VIEW app.v AS SELECT id FROM app.orders"} {
			if st := readerSafetyLast(t, sql, major); st.Verdict != VerdictSafe {
				t.Errorf("lost valid PG%d view: %+v", major, st)
			}
		}
	}
	got, err := UnprovenStatements("CREATE OR REPLACE VIEW app.v AS SELECT 1")
	if err != nil || len(got) != 1 {
		t.Errorf("replacement can lock an existing view: %q %v", got, err)
	}
}

func TestReaderEightReadOnly(t *testing.T) {
	t.Parallel()
	const table = "CREATE TABLE app.stage (id bigint)"
	for _, start := range []string{
		"BEGIN READ ONLY;",
		"START TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY;",
		"BEGIN; SET TRANSACTION READ ONLY;",
		"BEGIN READ ONLY; COMMIT AND CHAIN;",
		"BEGIN READ ONLY; SAVEPOINT s; ROLLBACK TO s;",
		"SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY; BEGIN;",
		"SET default_transaction_read_only = on;",
	} {
		for _, ddl := range []string{table, "CREATE SEQUENCE app.seq",
			"CREATE VIEW app.v AS SELECT 1", "CREATE INDEX ix ON app.orders(id)"} {
			st := readerSafetyLast(t, start+ddl, 19)
			readerEightNoCopy(t, st)
			if !strings.Contains(strings.ToLower(st.Note), "read") {
				t.Errorf("expected a read-only explanation after %q: %+v", start, st)
			}
		}
	}
	for _, prefix := range []string{"", "BEGIN READ WRITE;", "BEGIN READ ONLY;ROLLBACK;",
		"BEGIN READ ONLY;COMMIT;", "BEGIN; SET TRANSACTION READ WRITE;"} {
		if st := readerSafetyLast(t, prefix+table, 19); st.Verdict != VerdictSafe {
			t.Errorf("writable session after %q: %+v", prefix, st)
		}
	}
}

func TestReaderEightSplitValidation(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{
		"ADD CONSTRAINT positive CHECK (id > 0)",
		"ADD CONSTRAINT fk FOREIGN KEY (id) REFERENCES app.shipments(id)",
		"ALTER COLUMN id SET NOT NULL",
	} {
		ddl := "ALTER TABLE app.orders " + suffix
		st := readerSafetyLast(t, "BEGIN;"+ddl, 19)
		readerEightNoCopy(t, st)
		if !strings.Contains(strings.ToLower(st.Note), "commit") {
			t.Errorf("missing commit boundary: %+v", st)
		}
		st = readerSafetyLast(t, ddl, 19)
		if !strings.Contains(st.GuardedRewrite, "VALIDATE CONSTRAINT") ||
			!strings.Contains(strings.ToLower(st.Note+" "+st.GuardedRewrite), "commit") {
			t.Errorf("standalone validation needs separate committed phases: %+v", st)
		}
	}
}

func TestReaderEightIncidentOrigin(t *testing.T) {
	t.Parallel()
	inc := migrationIncident("CREATE INDEX CONCURRENTLY idx ON t(id)")
	for _, original := range []string{"", "CREATE INDEX idx ON t(id); /* open",
		"CREATE INDEX idx ON t(id); COMMENT ON INDEX idx IS 'note'",
		"BEGIN; CREATE INDEX idx ON t(id); COMMIT"} {
		f, ok := FindingFromIncident(32, original, inc, nil)
		if !ok || f.RecommendedSQL != "" || f.Detail["safe_alternative"] == inc.RecommendedSQL {
			t.Errorf("recommendation detached from %q: %+v", original, f)
		}
	}
	f, ok := FindingFromIncident(32, "/* ; */ CREATE INDEX idx ON t(id); -- ;", inc, nil)
	if !ok || f.RecommendedSQL != inc.RecommendedSQL {
		t.Errorf("lost valid one-statement finding: %+v", f)
	}
}
