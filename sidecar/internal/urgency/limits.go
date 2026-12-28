package urgency

import (
	"fmt"
	"math"
	"time"

	"github.com/pg-sage/sidecar/internal/words"
)

// NotMeasured is the rate of a window that has no measurement yet. Zero is a
// measurement: it says that nothing grew.
func NotMeasured() float64 { return math.NaN() }

// Disk is free space and growth. Rates are bytes per day, each measured over
// its own window, NotMeasured while that window has too few samples. Free below
// zero means nobody knows the size of the disk.
//
// The caller prepares the rates. The 1 h rate counts only when the used space
// grew in at least 3 samples in a row; before that it is NotMeasured. A fall of
// more than 10% starts a new series. Growth of the change log directory up to
// max_wal_size is not growth.
type Disk struct {
	Free                          int64
	PerDay1h, PerDay24h, PerDay7d float64
}

func (d Disk) judge(at time.Time) result {
	if d.Free < 0 {
		return unknown("pg_sage does not know how big this disk is.")
	}
	if d.Free == 0 {
		return now("The disk is full, so nothing can be saved.")
	}
	r := d.byGrowth(at)
	if d.Free < diskLow {
		return r.atLeast(ThisWeek, "Less than 1 GB is free on this disk.")
	}
	return r
}

func (d Disk) byGrowth(at time.Time) result {
	worst := d.worst()
	if math.IsNaN(worst) {
		return unknown("pg_sage has not measured yet how fast this disk fills up.")
	}
	if worst <= 0 {
		return none("The disk is not filling up.")
	}
	hours := float64(d.Free) / worst * 24
	return deadline(at, hours, diskNow, diskPlan,
		"The disk is full "+inAbout(hours)+" if it keeps growing like this.")
}

// worst is the fastest measured growth, NotMeasured when there is none.
func (d Disk) worst() float64 {
	worst := NotMeasured()
	for _, rate := range []float64{d.PerDay1h, d.PerDay24h, d.PerDay7d} {
		if math.IsNaN(worst) || rate > worst {
			worst = rate
		}
	}
	return worst
}

// Slot is data kept for a sync tool that reads the database's change stream.
type Slot struct {
	Reading  bool // the tool is connected and reads
	Retained int64
	Disk     Disk // with the growth that this slot causes
}

func (s Slot) judge(at time.Time) result {
	r := s.Disk.judge(at)
	if s.Reading {
		return r
	}
	return r.atLeast(ThisWeek,
		"A sync tool stopped reading and holds "+words.Size(s.Retained)+" on disk.")
}

// Column is an integer column that stores IDs from one counter: the key
// itself, or a column in another table that references it.
type Column struct {
	Name string
	Type string // "smallint" | "integer" | "bigint"
}

func (c Column) limit() (int64, bool) {
	switch c.Type {
	case "smallint":
		return math.MaxInt16, true
	case "integer":
		return math.MaxInt32, true
	case "bigint":
		return math.MaxInt64, true
	}
	return 0, false
}

// Counter is an ID counter. Max is the counter's own limit, 0 if not read.
type Counter struct {
	Last    int64
	PerDay  float64       // new IDs per day; 0 when none were seen, or NotMeasured
	Trend   time.Duration // how long PerDay was measured; under 24 h it can only raise
	Max     int64
	Columns []Column
}

// Limit is the smallest number that stops new rows, and the column that sets
// it ("" when it is the counter itself).
func (c Counter) Limit() (limit int64, column string, ok bool) {
	limit = c.Max
	for _, col := range c.Columns {
		n, known := col.limit()
		if !known {
			return 0, "", false
		}
		if limit <= 0 || n < limit || (n == limit && column == "") {
			limit, column = n, col.Name
		}
	}
	return limit, column, limit > 0
}

func (c Counter) judge(at time.Time) result {
	limit, _, ok := c.Limit()
	if !ok || c.Last < 0 {
		return unknown("pg_sage could not read how far this ID counter can go.")
	}
	if c.Last >= limit {
		return now("The ID counter is used up, so new rows cannot be saved.")
	}
	used := float64(c.Last) / float64(limit)
	if !(c.PerDay > 0) { // also when it is not measured
		return c.byShare(used)
	}
	hours := float64(limit-c.Last) / c.PerDay * 24
	r := deadline(at, hours, counterNow, counterPlan,
		"The ID counter runs out "+inAbout(hours)+" at this pace.")
	share := c.byShare(used)
	if c.Trend < trendCounts && r.urgency.Rank() <= share.urgency.Rank() {
		return share
	}
	if used >= counterNearly {
		return r.atLeast(ThisMonth, usedUp(used)+".")
	}
	return r
}

// byShare judges a counter whose growth is zero or not known well enough.
func (c Counter) byShare(used float64) result {
	why := usedUp(used)
	if c.PerDay == 0 && c.Trend >= trendCounts {
		why += " and no new ones were seen"
	}
	if used >= counterFull {
		return plan(ThisMonth, why+".")
	}
	return none(why + ".")
}

func usedUp(used float64) string {
	return fmt.Sprintf("%.0f%% of the IDs are used", math.Floor(used*100))
}

// RowAge is the age of the oldest row version that cleanup has not marked as
// permanent, in transactions. Postgres stops accepting writes near 2.1
// billion; it starts its own cleanup at StartsAt (200 million by default).
type RowAge struct {
	Age      int64
	PerDay   float64
	StartsAt int64
}

// stopsAt is 2^31 less the 3 million transactions Postgres keeps in reserve.
const stopsAt = math.MaxInt32 - 3_000_000

func (r RowAge) judge(at time.Time) result {
	if r.StartsAt <= 0 || r.Age < 0 {
		return unknown("pg_sage could not read how old the oldest rows are.")
	}
	if r.Age >= stopsAt {
		return now("Postgres has stopped accepting writes.")
	}
	// StartsAt can be set as high as 2 billion, so twice that is no limit.
	if float64(r.Age) < min(freezeOverdue*float64(r.StartsAt), freezeAlarm) {
		return none("Postgres does this cleanup by itself, and it is on time.")
	}
	why := "Cleanup is far behind. If it never catches up, Postgres stops accepting writes."
	if r.PerDay > 0 {
		hours := float64(stopsAt-r.Age) / r.PerDay * 24
		if d := deadline(at, hours, counterNow, counterPlan, why); d.urgency != None {
			return d
		}
	}
	return plan(ThisWeek, why)
}

// Support is the last day on which the installed version gets fixes.
type Support struct{ Ends time.Time }

func (s Support) judge(at time.Time) result {
	switch {
	case s.Ends.IsZero():
		return unknown("pg_sage does not know when support for this version ends.")
	case !at.Before(s.Ends.AddDate(0, 0, 1)):
		return plan(ThisMonth, "This version of Postgres gets no more fixes.")
	case !at.Before(s.Ends):
		return plan(ThisMonth, "Support for this version of Postgres ends today.")
	case s.Ends.Sub(at) <= supportWindow:
		return plan("", "This version of Postgres soon gets no more fixes.").until(s.Ends)
	}
	return none("This version of Postgres still gets fixes.")
}
