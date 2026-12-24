package briefing

import "time"

func weeklyDue(schedule string, now, after time.Time) (time.Time, bool) {
	weekday := time.Monday
	switch schedule {
	case "0 9 * * 5":
		weekday = time.Friday
	case "0 9 * * 1":
	default:
		return time.Time{}, false
	}
	days := (int(now.Weekday()) - int(weekday) + 7) % 7
	at := time.Date(now.Year(), now.Month(), now.Day()-days, 9, 0, 0, 0, now.Location())
	return at, !now.Before(at) && now.Sub(at) < 48*time.Hour && after.Before(at)
}

func weeklySchedule(value string) bool {
	return value == "0 9 * * 1" || value == "0 9 * * 5"
}
