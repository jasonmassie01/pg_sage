package migration

import (
	"strings"
	"testing"
)

// These are static, concurrent reviews of complete scripts. The corresponding
// server lock and rewrite behavior is exercised by TestReaderTenLive.
func TestReaderElevenRefresh(t *testing.T) {
	t.Parallel()
	const daily = "REFRESH MATERIALIZED VIEW CONCURRENTLY app.daily_sales"
	for _, prefix := range []string{daily, "REFRESH MATERIALIZED VIEW app.daily_sales"} {
		rep := mustReview(t, nil, prefix+";"+daily, ReviewOptions{PGVersion: 19})
		if len(rep.Statements) != 2 {
			t.Fatalf("expected two refreshes: %+v", rep)
		}
		last := rep.Statements[1]
		readerEightNoCopy(t, last)
		if !strings.Contains(strings.ToLower(last.Note), "recheck") {
			t.Errorf("missing stale view guidance: %+v", last)
		}
		for _, st := range rep.Statements {
			if st.Statement != daily {
				continue
			}
			if len(st.Annotations) != 1 || st.Annotations[0].LockLevel != "EXCLUSIVE" ||
				st.Annotations[0].Table != "app.daily_sales" || st.LockTimeoutMissing {
				t.Errorf("refresh %d lost its lock or target: %+v", st.Index, st)
			}
		}
	}
	for _, prefix := range []string{nineMat, "BEGIN;" + daily + ";ROLLBACK"} {
		st := readerSafetyLast(t, prefix+";"+daily, 19)
		if strings.Contains(strings.ToLower(st.Note), "recheck") ||
			(st.Verdict == VerdictSafe) != parserAvailable || len(st.Annotations) != 1 {
			t.Errorf("unrelated or rolled-back change: %+v", st)
		}
	}
}

func TestReaderElevenGenerated(t *testing.T) {
	t.Parallel()
	const add = "ALTER TABLE app.lines ADD COLUMN "
	const expr = "sample float8 GENERATED ALWAYS AS (random()) STORED"
	const wait = "SET lock_timeout=100;"
	for _, sql := range []string{wait + add + expr,
		wait + add + "IF NOT EXISTS " + expr,
		"CREATE TABLE app.lines(id int);" + wait + add + expr,
		wait + "BEGIN READ ONLY;" + add + expr} {
		st := readerSafetyLast(t, sql, 19)
		readerEightNoCopy(t, st)
		if st.LockTimeoutMissing || len(st.Hazards) != 1 || !st.Hazards[0].RequiresRewrite {
			t.Errorf("timeout or generated rewrite lost: %+v", st)
		}
		notes := strings.ToLower(st.Note)
		for _, part := range []string{"immutable", "same session"} {
			if strings.Count(notes, part) != 1 {
				t.Errorf("wanted one %q reminder: %+v", part, st)
			}
		}
		if strings.Contains(sql, "READ ONLY") && !strings.Contains(notes, "read-write") {
			t.Errorf("read-only transaction warning lost: %+v", st)
		}
	}
	st := readerSafetyLast(t, wait+"RESET lock_timeout;"+add+expr, 19)
	if !st.LockTimeoutMissing || strings.Contains(st.Note, "same session") ||
		!strings.Contains(st.Note, "immutable") || st.GuardedRewrite != "" {
		t.Errorf("reset timeout leaked or validation lost: %+v", st)
	}
}

func TestReaderElevenBatch(t *testing.T) {
	t.Parallel()
	const cache = "CREATE SEQUENCE app.invoice_no CACHE 0"
	for _, sql := range []string{tenChange + ";" + cache, cache + ";" + tenChange} {
		rep := mustReview(t, nil, sql, ReviewOptions{PGVersion: 17})
		notes := strings.ToLower(strings.Join(rep.Notes, " "))
		if len(rep.Statements) != 2 || !strings.Contains(notes, "2 statements") ||
			strings.Contains(notes, "match no") || !strings.Contains(notes, "not proven safe") {
			t.Errorf("summary denies a known hazard or loses the count: %+v", rep)
		}
		for _, st := range rep.Statements {
			readerEightNoCopy(t, st)
			if st.Status != StatementUnrecognized || (st.Statement == tenChange &&
				(len(st.Hazards) != 1 || !st.Hazards[0].RequiresRewrite)) {
				t.Errorf("lost uncertainty or stored rewrite: %+v", st)
			}
		}
	}
	rep := mustReview(t, nil, tenChange, ReviewOptions{PGVersion: 17})
	if !hasNote(rep, "1 statement") || hasNote(rep, "match no") {
		t.Errorf("singular summary: %v", rep.Notes)
	}
}
