package migration

import (
	"strings"
	"testing"
)

func TestReader19SupportWarning(t *testing.T) {
	t.Parallel()
	for _, pg := range []int{0, 14, 140015, 15, 180000, 19} {
		rep := mustReview(t, nil, "ALTER TABLE t ADD c int", ReviewOptions{PGVersion: pg})
		notes := strings.Join(rep.Notes, " ")
		if strings.Contains(notes, "community support") != (serverMajor(rep.PGVersion) == 14) {
			t.Errorf("target %d, notes %q", pg, notes)
		}
		if pg == 0 && !strings.Contains(notes, "assumes PostgreSQL 14") {
			t.Errorf("no server should identify the conservative default, got %q", notes)
		}
	}
}
