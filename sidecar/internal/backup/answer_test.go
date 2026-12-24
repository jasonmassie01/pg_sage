package backup

import (
	"strings"
	"testing"
	"time"
)

var today = time.Date(2026, 12, 22, 23, 45, 0, 0, time.UTC)

// Output is a value. The persistent store tests cover concurrency, audit and failure.
func TestBackupAnswerEdits(t *testing.T) {
	who, date := "host", "2026-12-01"
	row, err := (Answer{}).Apply(Edit{Who: &who, TestedOn: &date}, today)
	if err != nil || row.Who != who || row.TestedOn != date || row.RemindMonths != 3 {
		t.Fatalf("initial answer %+v, %v", row, err)
	}
	for _, pair := range [][2]string{{"host", "2026-12-23"}, {"own", "2026-02-29"},
		{"unsure", date}, {"nobody", date}, {"maybe", ""}, {"", ""}} {
		if _, err := row.Apply(Edit{Who: &pair[0], TestedOn: &pair[1]}, today); err == nil {
			t.Errorf("accepted invalid answer %v", pair)
		}
	}
	next, months := "nobody", 6
	changed, err := row.Apply(Edit{Who: &next, RemindMonths: &months}, today)
	if err != nil || changed.TestedOn != "" || changed.RemindMonths != 6 {
		t.Fatalf("changed %+v, %v", changed, err)
	}
	long := strings.Repeat("è", 501)
	if _, err := row.Apply(Edit{Note: &long}, today); err == nil {
		t.Error("accepted an oversized note")
	}
	for _, m := range []int{0, -3, 1, 4, 7} {
		if _, err := row.Apply(Edit{RemindMonths: &m}, today); err == nil {
			t.Errorf("accepted invalid interval %d", m)
		}
	}
}

func TestRecoveryEvidencePriority(t *testing.T) {
	fresh := Answer{Who: "host", TestedOn: "2026-12-01", RemindMonths: 3}
	for _, c := range []struct {
		in           Input
		state, issue string
	}{
		{Input{}, "unknown", "no_known_backup"},
		{Input{Answer: Answer{Who: "unsure"}}, "unknown", "backup_unsure"},
		{Input{Answer: Answer{Who: "nobody"}}, "plan", "backup_nobody"},
		{Input{Answer: fresh, Offline: true, Failed: true}, "unchecked", ""},
		{Input{Answer: fresh, Failed: true, Off: true}, "plan", "test_restore_failed"},
		{Input{Answer: fresh, Off: true}, "plan", "backup_off_at_host"},
		{Input{Answer: fresh, Failing: true}, "plan", "old_backup"},
		{Input{Answer: fresh, LastGood: today.Add(-27 * time.Hour)}, "plan", "old_backup"},
		{Input{LastGood: today.Add(-26 * time.Hour)}, "plan", "restore_not_tested"},
		{Input{Answer: Answer{Who: "own", TestedOn: "2026-09-21"}}, "plan", "restore_test_due"},
		{Input{Answer: fresh}, "ok", ""},
		{Input{LastPass: today.Add(-time.Hour)}, "ok", ""},
	} {
		got := Judge(c.in, today)
		if got.State != c.state || got.Issue != c.issue || got.Text == "" {
			t.Errorf("%+v => %+v, expected %s/%s", c.in, got, c.state, c.issue)
		}
	}
}

func TestRestoreCalendarClampsToLastDay(t *testing.T) {
	got := Judge(Input{Answer: Answer{Who: "own", TestedOn: "2026-11-30"}}, today)
	if got.Next != "2027-02-28" || got.State != "ok" || !strings.Contains(got.Text, "told") {
		t.Fatalf("wrong due date or attribution %+v", got)
	}
}
