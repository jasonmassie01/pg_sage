// Package backup keeps a person's recovery plan separate from observed proof.
// Self-reported answers never authorize database writes or unlock an agent.
package backup

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

type Answer struct {
	Who          string     `json:"who"`
	TestedOn     string     `json:"tested_on"`
	RemindMonths int        `json:"remind_months"`
	Note         string     `json:"note,omitempty"`
	Version      int64      `json:"version"`
	DiskHostAt   *time.Time `json:"disk_host_at,omitempty"`
	DiskBytes    int64      `json:"disk_bytes,omitempty"`
}

type Edit struct {
	Who          *string `json:"who"`
	TestedOn     *string `json:"tested_on"`
	RemindMonths *int    `json:"remind_months"`
	Note         *string `json:"note"`
	Version      int64   `json:"version"`
	DiskHost     *bool   `json:"-"`
	DiskBytes    *int64  `json:"-"`
}

type Invalid string

func (e Invalid) Error() string { return string(e) }

var ErrConflict = errors.New("the database or answer changed, reload the backup details")

func (a Answer) Apply(e Edit, now time.Time) (Answer, error) {
	if e.DiskHost != nil || e.DiskBytes != nil {
		return a.withDisk(e, now)
	}
	if e.Who != nil {
		switch *e.Who {
		case "host", "own":
		case "nobody", "unsure":
			a.TestedOn = ""
		default:
			return a, Invalid("Choose one of the four answers.")
		}
		a.Who = *e.Who
	}
	if e.TestedOn != nil {
		a.TestedOn = *e.TestedOn
	}
	if e.Note != nil {
		a.Note = strings.TrimSpace(*e.Note)
	}
	if a.RemindMonths == 0 {
		a.RemindMonths = 3
	}
	if e.RemindMonths != nil {
		a.RemindMonths = *e.RemindMonths
	}
	if a.RemindMonths != 3 && a.RemindMonths != 6 {
		return a, Invalid("Choose a reminder every three or six months.")
	}
	if utf8.RuneCountInString(a.Note) > 500 || strings.ContainsRune(a.Note, 0) {
		return a, Invalid("Keep the note to 500 characters.")
	}
	if a.TestedOn != "" {
		if a.Who != "host" && a.Who != "own" {
			return a, Invalid("Say first who makes the backups.")
		}
		if t, err := time.Parse(time.DateOnly, a.TestedOn); err != nil || t.IsZero() {
			return a, Invalid("Use a calendar date in the form YYYY-MM-DD.")
		} else if t.After(now) {
			return a, Invalid("The test date is in the future.")
		}
	}
	if a.Who == "" {
		return a, Invalid("Choose one of the four answers.")
	}
	return a, nil
}

func (a Answer) withDisk(e Edit, now time.Time) (Answer, error) {
	if (e.DiskBytes == nil) == (e.DiskHost == nil) {
		return a, Invalid("Choose a capacity or host monitoring.")
	}
	a.DiskBytes, a.DiskHostAt = 0, nil
	if e.DiskBytes != nil {
		if *e.DiskBytes < 1 || *e.DiskBytes > 1<<50 {
			return a, Invalid("Choose a disk size up to 1 PiB.")
		}
		a.DiskBytes = *e.DiskBytes
	} else if *e.DiskHost {
		a.DiskHostAt = &now
	}
	return a, nil
}
