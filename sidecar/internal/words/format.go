// Package words formats measured quantities for human readers. Producers
// keep machine-readable values and UTC timestamps separately.
package words

import (
	"math"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // IANA zones even when the host lacks a zone database.
)

type number interface {
	~int | ~int32 | ~int64 | ~uint | ~uint32 | ~uint64 | ~float32 | ~float64
}

func valid(n float64) bool { return n >= 0 && !math.IsInf(n, 0) }

func grouped(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func decimal(n float64) string {
	if n == 0 {
		return "0"
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}

// Count rounds before choosing the next unit so 999,999 becomes 1 million.
func Count[T number](value T) string {
	n := float64(value)
	if !valid(n) {
		return ""
	}
	n = math.Round(n)
	switch {
	case n < 1000:
		return decimal(n)
	case n < 10000:
		n = math.Round(n/100) * 100
	case n < 100000:
		n = math.Round(n/1000) * 1000
	case n < 1e6:
		n = math.Round(n/10000) * 10000
	}
	if n < 1e6 {
		return grouped(int64(n))
	}
	if tenths := math.Round(n / 1e5); tenths < 10000 {
		return decimal(tenths/10) + " million"
	}
	return decimal(math.Round(n/1e8)/10) + " billion"
}

func CountOf[T number](n T, one, many string) string {
	label := Count(n)
	if label == "" {
		return ""
	}
	if label == "1" {
		return label + " " + one
	}
	return label + " " + many
}

// Percent takes a percentage, not a ratio. Never round an almost full
// resource up to full.
func Percent(n float64) string {
	if !valid(n) {
		return ""
	}
	if n > 0 && n < 1 {
		return "less than 1%"
	}
	return decimal(math.Floor(n)) + "%"
}

// Slower takes the percentage increase in elapsed time.
func Slower(n float64) string {
	if !valid(n) {
		return ""
	}
	if n < 100 {
		return Percent(n) + " slower"
	}
	return decimal(math.Round(1+n/100)) + " times slower"
}

// Size uses the binary units PostgreSQL uses.
func Size[T number](n T) string {
	return strings.Replace(SizeLabel(n), ".0 ", " ", 1)
}

// SizeLabel keeps a trailing decimal on small estimates in preflight,
// Check-up and approvals so operators can compare them side by side.
func SizeLabel[T number](n T) string {
	b := float64(n)
	if !valid(b) {
		return ""
	}
	if b < 1<<20 {
		return "less than 1 MB"
	}
	unit, v := "MB", b/(1<<20)
	if b >= 1<<40 {
		unit, v = "TB", b/(1<<40)
	} else if b >= 1<<30 {
		unit, v = "GB", b/(1<<30)
	}
	if v < 10 {
		v = math.Round(v*10) / 10
		if v < 10 {
			return strconv.FormatFloat(v, 'f', 1, 64) + " " + unit
		}
	}
	return decimal(math.Round(v)) + " " + unit
}

func SizeExact(n int64) string {
	if n < 0 {
		return ""
	}
	if n == 1 {
		return "1 byte"
	}
	exact := grouped(n) + " bytes"
	if n < 1<<20 {
		return exact
	}
	return SizeLabel(n) + " (" + exact + ")"
}

func Duration(d time.Duration) string { return Seconds(d.Seconds()) }

func Seconds(n float64) string {
	if !valid(n) {
		return ""
	}
	unit := "second"
	switch {
	case n < 0.001:
		return "less than 0.001 seconds"
	case n < 1:
		precision := math.Pow10(int(-math.Floor(math.Log10(n))))
		n = math.Round(n*precision) / precision
	case n < 90:
		n = math.Round(n)
	case n < 5400:
		n, unit = math.Round(n/60), "minute"
	case n < 72*3600:
		n, unit = math.Round(n/3600), "hour"
	case n < 60*86400:
		n, unit = math.Round(n/86400), "day"
	default:
		n, unit = math.Round(n/(30*86400)), "month"
	}
	if n != 1 {
		unit += "s"
	}
	return decimal(n) + " " + unit
}

func location(zone string) *time.Location {
	if zone == "" || zone == "Local" {
		return time.UTC
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.UTC
	}
	return loc
}

func Day(t time.Time, zone string) string {
	if t.IsZero() {
		return ""
	}
	return t.In(location(zone)).Format("2 Jan 2006")
}

func Clock(t, now time.Time, zone string) string {
	if t.IsZero() {
		return ""
	}
	loc := location(zone)
	t, now = t.In(loc), now.In(loc)
	if t.Year() != now.Year() {
		return t.Format("2 Jan 2006 15:04")
	}
	if t.YearDay() != now.YearDay() {
		return t.Format("2 Jan 15:04")
	}
	return t.Format("15:04")
}

func AlertTime(t time.Time, zone string) string {
	if t.IsZero() {
		return ""
	}
	return t.In(location(zone)).Format("2 Jan 15:04 MST")
}

// SlackTime is a Slack date tag with a fully specified UTC fallback.
// Append only a trusted timestamp, separately from escaped message text.
func SlackTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return "<!date^" + strconv.FormatInt(t.Unix(), 10) + "^{date_short_pretty} {time}|" +
		t.UTC().Format("2 Jan 2006 15:04 UTC") + ">"
}
