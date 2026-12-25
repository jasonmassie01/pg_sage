package config

import (
	"errors"
	"fmt"
	"strings"
)

// RUN-01: a setting saved through the API passes the validators of the
// start, and a stored setting that fails them is left out with its group
// instead of ending the start.

// SettingError is a refused setting with two readings: Err names the key,
// for the log and a config file; Plain is the sentence for the page.
type SettingError struct {
	Plain string
	Err   error
}

func (e *SettingError) Error() string { return e.Err.Error() }

func (e *SettingError) Unwrap() error { return e.Err }

func plainly(plain, format string, args ...any) error {
	return &SettingError{Plain: plain, Err: fmt.Errorf(format, args...)}
}

// PlainReason is the sentence a person reads for a refused setting. A rule
// without one is shown as it is, without the text wrapped around it.
func PlainReason(err error) string {
	if err == nil {
		return ""
	}
	var setting *SettingError
	if errors.As(err, &setting) {
		return setting.Plain
	}
	message := err.Error()
	mark := ErrInvalidCandidate.Error() + ": "
	if at := strings.LastIndex(message, mark); at >= 0 {
		return message[at+len(mark):]
	}
	return message
}

// SetCandidateCheck adds the start's checks that this package cannot make
// itself to every later Apply and Resync; nil removes them.
func (c *ConfigController) SetCandidateCheck(check func(*Config) error) {
	if check == nil {
		c.check.Store(nil)
		return
	}
	c.check.Store(&check)
}

// CheckCandidate reports whether the start would accept candidate.
func (c *ConfigController) CheckCandidate(candidate *Config) error {
	if err := candidate.Validate(); err != nil {
		return err
	}
	if check := c.check.Load(); check != nil {
		return (*check)(candidate)
	}
	return nil
}

// SkippedGroup is a group of stored settings (the first part of their keys)
// that is not in force because the whole would be invalid with it.
type SkippedGroup struct {
	Group  string   `json:"group"`
	Reason string   `json:"reason"`
	Keys   []string `json:"keys"`
	// Detail is the refusal that names the key, for the log.
	Detail string `json:"-"`
}

// SetSkippedGroups records the groups an override replay left out.
func (c *Config) SetSkippedGroups(groups []SkippedGroup) {
	if c != nil {
		c.skippedGroups = copySkippedGroups(groups)
	}
}

// SkippedGroups returns a copy of the groups left out; nil when there are
// none.
func (c *Config) SkippedGroups() []SkippedGroup {
	if c == nil {
		return nil
	}
	return copySkippedGroups(c.skippedGroups)
}

func copySkippedGroups(groups []SkippedGroup) []SkippedGroup {
	out := append([]SkippedGroup(nil), groups...)
	for i := range out {
		out[i].Keys = append([]string(nil), out[i].Keys...)
	}
	return out
}
