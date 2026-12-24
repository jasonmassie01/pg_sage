package urgency_test

import (
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/card"
	u "github.com/pg-sage/sidecar/internal/urgency"
)

const (
	hour = time.Hour
	day  = 24 * hour
	gb   = 1 << 30
)

var (
	at  = time.Date(2026, 12, 22, 13, 12, 0, 0, time.UTC)
	nan = u.NotMeasured()
)

type row struct {
	name    string
	fact    u.Fact
	urgency u.Urgency
	by      time.Duration // from now; 0 means no date
	horizon string
	unsure  bool // "Can't tell"
}

func disk(freeGB, perDayGB float64) u.Disk {
	return u.Disk{Free: int64(freeGB * gb), PerDay24h: perDayGB * gb}
}

func counter(last int64, perDay float64, columns ...string) u.Counter {
	c := u.Counter{Last: last, PerDay: perDay, Trend: day, Max: math.MaxInt64}
	for _, typ := range columns {
		c.Columns = append(c.Columns, u.Column{Name: typ, Type: typ})
	}
	return c
}

func diskRows() []row {
	return []row{
		{"disk, just under 48 h", disk(47, 24), u.Now, 47 * hour, "", false},
		{"disk, 48 h", disk(48, 24), u.Plan, 48 * hour, "", false},
		{"disk, 59 days", disk(59, 1), u.Plan, 59 * day, "", false},
		{"disk, 60 days", disk(60, 1), u.None, 0, "", false},
		{"disk full", disk(0, 0), u.Now, 0, "", false},
		{"disk not growing", disk(1, 0), u.None, 0, "", false},
		{"disk shrinking", disk(1, -5), u.None, 0, "", false},
		{"disk of unknown size", u.Disk{Free: -1, PerDay1h: gb}, u.None, 0, "", true},
		{"disk not measured", u.Disk{Free: gb, PerDay1h: nan, PerDay24h: nan, PerDay7d: nan},
			u.None, 0, "", true},
		{"disk under 1 GB, not growing", disk(0.99, 0), u.Plan, 0, u.ThisWeek, false},
		{"disk under 1 GB, not measured", u.Disk{Free: gb - 1, PerDay1h: nan, PerDay24h: nan,
			PerDay7d: nan}, u.Plan, 0, u.ThisWeek, false},
		{"disk under 1 GB, full in 99 days", disk(0.99, 0.01), u.Plan, 0, u.ThisWeek, false},
		{"disk under 1 GB, full in 50 days", disk(0.5, 0.01), u.Plan, 50 * day, "", false},
		{"disk under 1 GB, full in 12 h", disk(0.5, 1), u.Now, 12 * hour, "", false},
		{"worst window is 1 h", u.Disk{Free: 40 * gb, PerDay1h: 24 * gb, PerDay24h: gb,
			PerDay7d: gb}, u.Now, 40 * hour, "", false},
		{"1 h does not count yet", u.Disk{Free: 40 * gb, PerDay1h: nan, PerDay24h: gb,
			PerDay7d: gb}, u.Plan, 40 * day, "", false},
		{"worst window is 7 d", u.Disk{Free: 10 * gb, PerDay1h: nan, PerDay24h: 0, PerDay7d: gb},
			u.Plan, 10 * day, "", false},
	}
}

func counterRows() []row {
	const int4 = math.MaxInt32
	young := func(last int64, perDay float64) u.Counter {
		c := counter(last, perDay, "integer")
		c.Trend = day - time.Second
		return c
	}
	return []row{
		{"counter, 29 days", counter(int4-29_000, 1000, "integer"), u.Now, 29 * day, "", false},
		{"counter, 30 days", counter(int4-30_000, 1000, "integer"), u.Plan, 30 * day, "", false},
		{"counter, 364 days", counter(int4-364_000, 1000, "integer"), u.Plan, 364 * day, "", false},
		{"counter, 365 days", counter(int4-365_000_000, 1e6, "integer"), u.None, 0, "", false},
		{"counter, 365 days, over 95%", counter(int4-365_000, 1000, "integer"),
			u.Plan, 0, u.ThisMonth, false},
		{"counter, slow, 95%", counter(2_040_109_465, 1, "integer"), u.Plan, 0, u.ThisMonth, false},
		{"counter, slow, 94.9%", counter(2_040_109_464, 1, "integer"), u.None, 0, "", false},
		{"counter, short trend, slow, 88%", young(1_900_000_000, 1000),
			u.Plan, 0, u.ThisMonth, false},
		{"counter, short trend, 100 days, 88%", young(1_900_000_000, 2_474_836),
			u.Plan, 0, u.ThisMonth, false},
		{"counter, short trend, 100 days, 50%", young(int4/2, 10_737_418),
			u.Plan, 100 * day, "", false},
		{"counter, short trend, 10 days", young(int4-10_000_000, 1e6), u.Now, 10 * day, "", false},
		{"counter, short trend, slow, 50%", young(int4/2, 1000), u.None, 0, "", false},
		{"counter, quiet, 84.9%", counter(1_823_000_000, 0, "integer"), u.None, 0, "", false},
		{"counter, quiet, 85%", counter(1_825_361_101, 0, "integer"), u.Plan, 0, u.ThisMonth, false},
		{"counter, growth not measured, 88%", counter(1_900_000_000, nan, "integer"),
			u.Plan, 0, u.ThisMonth, false},
		{"counter used up", counter(int4, 0, "integer"), u.Now, 0, "", false},
		{"bigint counter, integer reference", counter(int4-10_000, 1000, "bigint", "integer"),
			u.Now, 10 * day, "", false},
		{"counter with a low limit of its own", u.Counter{Last: 990, PerDay: 1, Trend: day,
			Max: 1000, Columns: []u.Column{{Name: "id", Type: "bigint"}}}, u.Now, 10 * day, "", false},
		{"counter with an unknown type", counter(1, 1, "numeric"), u.None, 0, "", true},
		{"counter without a limit", u.Counter{Last: 1}, u.None, 0, "", true},
	}
}

func ageRows() []row {
	return []row{
		{"rows at twice the start age", u.RowAge{Age: 400_000_000, StartsAt: 200_000_000},
			u.Plan, 0, u.ThisWeek, false},
		{"rows old, 20 days left", u.RowAge{Age: 1_944_483_647, PerDay: 10_000_000,
			StartsAt: 200_000_000}, u.Now, 20 * day, "", false},
		{"rows old, 100 days left", u.RowAge{Age: 1_144_483_647, PerDay: 10_000_000,
			StartsAt: 200_000_000}, u.Plan, 100 * day, "", false},
		{"rows old, cleanup starts at 1.5 billion", u.RowAge{Age: 1_944_483_647,
			PerDay: 10_000_000, StartsAt: 1_500_000_000}, u.Now, 20 * day, "", false},
		{"rows below the alarm age, late start", u.RowAge{Age: 1_599_999_999,
			StartsAt: 1_500_000_000}, u.None, 0, "", false},
		{"rows past the stop", u.RowAge{Age: math.MaxInt32, StartsAt: 1}, u.Now, 0, "", false},
		{"row age not read", u.RowAge{}, u.None, 0, "", true},

		{"support ends in 90 days", u.Support{Ends: at.Add(90 * day)}, u.Plan, 90 * day, "", false},
		{"support ends in 91 days", u.Support{Ends: at.Add(91 * day)}, u.None, 0, "", false},
		{"support ended today", u.Support{Ends: at}, u.Plan, 0, u.ThisMonth, false},
		{"support unknown", u.Support{}, u.None, 0, "", true},
	}
}

func stateRows() []row {
	return []row{
		{"unreachable", u.Unreachable{Since: at.Add(-time.Minute)}, u.Now, 0, "", false},
		{"no known backup", u.Backup{}, u.Plan, 0, u.ThisWeek, false},
		{"fresh backup", u.Backup{LastGood: at.Add(-26 * hour), MaxAge: 26 * hour},
			u.None, 0, "", false},
		{"backup too old", u.Backup{LastGood: at.Add(-27 * hour), MaxAge: 26 * hour},
			u.Plan, 0, u.ThisWeek, false},
		{"backup failing", u.Backup{LastGood: at, MaxAge: 26 * hour, Failing: true},
			u.Plan, 0, u.ThisWeek, false},
		{"backup failing, without a rule", u.Backup{LastGood: at, Failing: true},
			u.Plan, 0, u.ThisWeek, false},
		{"backup without a rule", u.Backup{LastGood: at}, u.None, 0, "", true},

		{"79 of 100 connections", u.Connections{Used: 79, Max: 100}, u.None, 0, "", false},
		{"80 of 100 connections", u.Connections{Used: 80, Max: 100}, u.Plan, 0, u.ThisWeek, false},
		{"100 of 100 connections", u.Connections{Used: 100, Max: 100}, u.Now, 0, "", false},
		{"turned away", u.Connections{Used: 3, Max: 100, Refused: 1}, u.Now, 0, "", false},
		{"connection limit unknown", u.Connections{Used: 3}, u.None, 0, "", true},

		{"one waiter for a minute", u.LockWait{Waiters: 1, Longest: time.Minute},
			u.Now, 0, "", false},
		{"nine waiters for 59 s", u.LockWait{Waiters: 9, Longest: 59 * time.Second},
			u.None, 0, "", false},
		{"no waiter", u.LockWait{Longest: hour}, u.None, 0, "", false},
		{"idle for 30 minutes", u.IdleWork{Idle: 30 * time.Minute}, u.Plan, 0, u.ThisWeek, false},
		{"idle for 29 minutes", u.IdleWork{Idle: 29 * time.Minute}, u.None, 0, "", false},

		{"no statistics", u.MissingStatistics{Rows: 10_000}, u.Plan, 0, u.ThisWeek, false},
		{"no statistics, small", u.MissingStatistics{Rows: 9_999}, u.None, 0, "", false},
		{"no statistics, size unknown", u.MissingStatistics{Rows: -1}, u.None, 0, "", true},
		{"cleanup off for a table", u.CleanupOff{}, u.Plan, 0, u.ThisWeek, false},
		{"cleanup off everywhere", u.CleanupOff{WholeServer: true}, u.Plan, 0, u.ThisWeek, false},
		{"fsync off", u.UnsafeWrites{}, u.Now, 0, "", false},
		{"open to strangers", u.Exposed{ToStrangers: true}, u.Now, 0, "", false},
		{"open to too many", u.Exposed{}, u.Plan, 0, u.ThisWeek, false},
		{"data lost", u.DataLost{}, u.Now, 0, "", false},

		{"duplicate index, 500 GB", u.DuplicateIndex{Bytes: 500 * gb}, u.Tidy, 0, "", false},
		{"missing index, over 1 h a day", u.MissingIndex{SavedPerDay: hour + time.Second},
			u.Plan, 0, u.ThisMonth, false},
		{"missing index, 1 h a day", u.MissingIndex{SavedPerDay: hour}, u.Tidy, 0, "", false},
		{"missing index, 5 s a day", u.MissingIndex{SavedPerDay: 5 * time.Second},
			u.Tidy, 0, "", false},
		{"missing index, no gain", u.MissingIndex{}, u.None, 0, "", false},
		{"no result yet", nil, u.None, 0, "", true},
	}
}

// moreRows: the tidy conditions without a fact of their own, with their texts, a
// missed goal and a crash.
func moreRows() []row {
	rows := []row{
		{"upkeep without a reason", u.Upkeep{}, u.None, 0, "", true},
		{"goal missed", u.GoalMissed{}, u.Now, 0, "", false},
		{"crashed just now", u.Crashed{Last: at}, u.Now, 0, "", false},
		{"crashed, clock ahead", u.Crashed{Last: at.Add(time.Minute)}, u.Now, 0, "", false},
		{"crashed just under 30 minutes ago", u.Crashed{Last: at.Add(time.Second - 30*time.Minute)},
			u.Now, 0, "", false},
		{"crashed 30 minutes ago", u.Crashed{Last: at.Add(-30 * time.Minute)},
			u.None, 0, "", false},
		{"never crashed", u.Crashed{}, u.None, 0, "", false},
	}
	for condition, why := range map[string]string{
		"no_row_key":         "Two equal rows in this table cannot be told apart.",
		"cleanup_too_late":   "Cleanup of this table starts late.",
		"old_statistics":     "What Postgres knows about this table is old.",
		"busy_saves":         "Postgres saves more often than it must.",
		"broken_index":       "No search uses this index.",
		"statistics_detail":  "Postgres expects a wrong number of rows.",
		"sorts_on_disk":      "Big sorts are written to disk.",
		"unused_index":       "No search uses this index.",
		"long_query":         "It uses the server, but nobody waits for it.",
		"too_many_connects":  "The app opens new connections too often.",
		"wrong_size":         "This server has the wrong size for its work.",
		"rows_in_wrong_part": "Some rows are in the part for all other rows.",
		"old_summary":        "A stored summary is older than it should be.",
		"job_log_grows":      "The log of the scheduled jobs only grows.",
		"extension_old":      "A newer version of this extension is ready.",
		"setting_changed":    "A setting is not what it was.",
		"easy_to_delete":     "One step is enough to delete this server.",
	} {
		rows = append(rows, row{condition, u.Upkeep{Why: why}, u.Tidy, 0, "", false})
	}
	return rows
}

// severityAudit holds the wrong severities of DETECT-07 and of section 4 of
// the detection review, with the fixture numbers from there.
func severityAudit() []row {
	return []row{
		{"was critical: duplicate index of 8 kB", u.DuplicateIndex{Bytes: 8192},
			u.Tidy, 0, "", false},
		{"was critical: 0.055 ms to plan, 0.005 ms to run", u.Ratio{Name: "planning", Percent: 1100},
			u.None, 0, "", false},
		{"was critical: 79% cache hits for a minute", u.Ratio{Name: "cache hits", Percent: 79},
			u.None, 0, "", false},
		{"was critical: statement list 96% full", u.Ratio{Name: "statement list", Percent: 96},
			u.None, 0, "", false},
		{"was critical: 35 calls grew to 77", u.Ratio{Name: "growth", Percent: 120},
			u.None, 0, "", false},
		{"was critical: one 35 s report", u.Ratio{Name: "share of a minute", Percent: 58},
			u.None, 0, "", false},
		{"was critical: fast lookup, DETECT-M1", u.Ratio{Name: "share of a minute", Percent: 55},
			u.None, 0, "", false},
		{"was critical: table age 200.1 M", u.RowAge{Age: 200_100_000, PerDay: 20_000_000,
			StartsAt: 200_000_000}, u.None, 0, "", false},
		{"was critical: working slot with 5 GB, DETECT-M2", u.Slot{Reading: true, Retained: 5 * gb,
			Disk: disk(500, 0)}, u.None, 0, "", false},
		{"was a warning: abandoned slot with 500 GB, DETECT-M2", u.Slot{Retained: 500 * gb,
			Disk: disk(500, 0)}, u.Plan, 0, u.ThisWeek, false},
		{"was a warning: counter at 88.5%", counter(1_900_000_000, 0, "integer"),
			u.Plan, 0, u.ThisMonth, false},
		{"was a warning: 6,267 smallint values left", counter(26_500, 6267/12.0, "smallint"),
			u.Now, 12 * day, "", false},
		{"was silent: integer key at 99%, bigint counter, DETECT-05",
			counter(2_126_000_000, 0, "integer"), u.Plan, 0, u.ThisMonth, false},
		{"was a warning: disk full in 1.7 days", disk(17, 10), u.Now, 40*hour + 48*time.Minute,
			"", false},
		{"was silent: 3 GB left, 1 GB a day, DETECT-11", disk(3, 1), u.Plan, 3 * day, "", false},
		{"was silent: cleanup off, DETECT-08", u.CleanupOff{}, u.Plan, 0, u.ThisWeek, false},
		{"was silent: 400,000 rows, no statistics, DETECT-08", u.MissingStatistics{Rows: 400_000},
			u.Plan, 0, u.ThisWeek, false},
		{"was false: never analyzed after a reset, DETECT-20",
			u.MissingStatistics{Rows: 300_000, Has: true}, u.None, 0, "", false},
	}
}

func TestRules(t *testing.T) {
	for _, group := range [][]row{diskRows(), counterRows(), ageRows(), stateRows(), moreRows(),
		severityAudit()} {
		for _, r := range group {
			t.Run(r.name, func(t *testing.T) { check(t, r) })
		}
	}
}

func check(t *testing.T, r row) {
	urgency, by, horizon, why := u.Of(u.Signal{At: at, Fact: r.fact})
	if urgency != r.urgency || horizon != r.horizon || u.CantTell(why) != r.unsure {
		t.Errorf("got %q %q %q, want %q %q (unsure %v)", urgency, horizon, why, r.urgency,
			r.horizon, r.unsure)
	}
	switch {
	case (by == nil) != (r.by == 0):
		t.Errorf("deadline %v, want %v from now", by, r.by)
	case by != nil && by.Sub(at.Add(r.by)).Abs() > time.Second:
		t.Errorf("deadline %s, want %s", by, at.Add(r.by))
	}
	if urgency == u.Plan && by == nil && horizon == "" {
		t.Error("a plan without a date or a horizon")
	}
	if u.CantTell(why) && urgency != u.None {
		t.Error("urgent and unsure at the same time")
	}
	if bad := card.Lint(why); why == "" || len(bad) > 0 || card.Grade(why) > card.MaxGrade {
		t.Errorf("why %q: banned %v, grade %.1f", why, bad, card.Grade(why))
	}
}

// TestWhyNamesOnlyWhatWasSeen: no "0 GB", no "no new ones" without a measurement.
func TestWhyNamesOnlyWhatWasSeen(t *testing.T) {
	slot := func(bytes int64) u.Fact { return u.Slot{Retained: bytes, Disk: disk(100, 0)} }
	young := counter(1_940_000_000, 0, "integer")
	young.Trend = hour
	for want, f := range map[string]u.Fact{
		"Big sorts are written to disk.":                   u.Upkeep{Why: "Big sorts are written to disk."},
		"This goal is missed too often to last the month.": u.GoalMissed{},
		"Postgres crashed and started again.":              u.Crashed{Last: at},
		"90% of the IDs are used.":                         young,
		"An index here would save about 90 minutes a day.": u.MissingIndex{
			SavedPerDay: 90 * time.Minute},
		"An index here would save about 3 hours a day.": u.MissingIndex{
			SavedPerDay: 3 * hour},
		"A sync tool stopped reading and holds less than 1 MB on disk.": slot(5),
		"A sync tool stopped reading and holds 300 MB on disk.":         slot(300 << 20),
		"A sync tool stopped reading and holds 38 GB on disk.":          slot(38 * gb),
		"88% of the IDs are used.": counter(1_900_000_000, nan,
			"integer"),
		"88% of the IDs are used and no new ones were seen.": counter(1_900_000_000, 0,
			"integer"),
	} {
		if _, _, _, why := u.Of(u.Signal{At: at, Fact: f}); why != want {
			t.Errorf("got %q, want %q", why, want)
		}
	}
}
