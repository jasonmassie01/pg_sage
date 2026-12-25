package backup

import (
	"time"

	"github.com/pg-sage/sidecar/internal/urgency"
)

type Input struct {
	Answer
	Offline, Failed, Off, Failing bool
	LastGood, LastPass            time.Time
	MaxAge                        time.Duration
}

type State struct {
	State  string `json:"state"`
	Issue  string `json:"issue,omitempty"`
	Text   string `json:"text"`
	Next   string `json:"next_test_by,omitempty"`
	Source string `json:"restore_source,omitempty"`
}

// A report of a tested restore is attributed. It cannot override a
// failed test, a known policy breach or an unreadable observation source.
func Judge(in Input, now time.Time) State {
	if in.MaxAge <= 0 {
		in.MaxAge = 26 * time.Hour
	}
	seen := !in.LastGood.IsZero() && !in.LastGood.After(now)
	level, _, _, _ := urgency.Of(urgency.Signal{At: now,
		Fact: urgency.Backup{LastGood: in.LastGood, MaxAge: in.MaxAge, Failing: in.Failing}})
	switch {
	case in.Offline || now.IsZero():
		return State{State: "unchecked", Text: "Could not check the backup records."}
	case in.Failed:
		return plan("test_restore_failed", "The last test restore failed. Review its log.")
	case in.Off:
		return plan("backup_off_at_host", "Your host reports backups are off. Check your other copies.")
	case in.Failing || seen && level == urgency.Plan:
		return plan("old_backup", "New data may be missing from backups. Check the latest run.")
	}
	if !seen && in.Who == "nobody" {
		return plan("backup_nobody", "You told us there are no backups. Arrange a first copy.")
	}
	restore, source := lastRestore(in, now)
	if !restore.IsZero() {
		return restoreState(restore, in.RemindMonths, source, now)
	}
	switch {
	case seen:
		return plan("restore_not_tested", "A backup was observed. Test a restore on a separate database.")
	case in.Who == "host", in.Who == "own":
		return plan("restore_not_tested", "You told us backups are made. Record a successful test restore.")
	case in.Who == "unsure":
		return State{State: "unknown", Issue: "backup_unsure", Text: "Confirm who backs up this database."}
	default:
		return State{State: "unknown", Issue: "no_known_backup", Text: "Who backs up this database?"}
	}
}

func plan(issue, text string) State {
	return State{State: "plan", Issue: issue, Text: text}
}

func lastRestore(in Input, now time.Time) (time.Time, string) {
	last := in.LastPass
	if last.After(now) {
		last = time.Time{}
	}
	date, err := time.Parse(time.DateOnly, in.TestedOn)
	if err == nil && date.After(last) && !date.After(now) &&
		(in.Who == "host" || in.Who == "own") {
		return date, "reported"
	}
	return last.UTC(), "observed"
}

func restoreState(date time.Time, months int, source string, now time.Time) State {
	if months != 6 {
		months = 3
	}
	y, m, d := date.Date()
	lastDay := time.Date(y, m+time.Month(months)+1, 0, 0, 0, 0, 0, time.UTC)
	due := time.Date(y, m+time.Month(months), min(d, lastDay.Day()), 0, 0, 0, 0, time.UTC)
	text := "A restore passed on "
	if source == "reported" {
		text = "You told us a restore passed on "
	}
	s := State{State: "ok", Source: source, Text: text + date.Format("2 Jan 2006") + ".",
		Next: due.Format(time.DateOnly)}
	if !now.Before(due.AddDate(0, 0, 1)) {
		s.State, s.Issue = "plan", "restore_test_due"
		s.Text += " Test another restore on a separate database."
	}
	return s
}
