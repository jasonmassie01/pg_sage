//go:build cgo

package migration

import (
	"strings"
	"testing"
)

func TestReaderSafetyTemporalAdvice(t *testing.T) {
	t.Parallel()
	const sql = "ALTER TABLE app.t ADD CONSTRAINT uq UNIQUE (id, valid_at WITHOUT OVERLAPS)"
	for _, server := range []int{17, 18, 19} {
		st := readerSafetyLast(t, sql, server)
		if st.Verdict == VerdictSafe || st.GuardedRewrite != "" || len(st.Hazards) == 0 {
			t.Errorf("unsafe temporal advice: %+v", st)
		}
		for _, h := range st.Hazards {
			if strings.Contains(h.SafeAlternative, "CREATE UNIQUE INDEX") ||
				!strings.Contains(h.SafeAlternative, "WITHOUT OVERLAPS") {
				t.Errorf("would lose the range exclusion: %+v", h)
			}
		}
	}
}

func TestReaderSafetyQuotedEnforcement(t *testing.T) {
	t.Parallel()
	const sql = `ALTER TABLE t ADD CONSTRAINT "enforced" CHECK (id>0) NOT VALID`
	st := readerSafetyLast(t, sql, 14)
	if st.Status != StatementKnown || len(st.Hazards) != 1 ||
		st.Hazards[0].RuleID != "ddl_alter_table_lock" {
		t.Errorf("quoted name confused with syntax: %+v", st)
	}
}

func TestReaderSafetyProvenReindex(t *testing.T) {
	t.Parallel()
	st := readerSafetyLast(t, "REINDEX TABLE CONCURRENTLY app.t", 19)
	if st.Verdict != VerdictSafe || st.GuardedRewrite != "" {
		t.Errorf("known concurrent reindex lost: %+v", st)
	}
}
