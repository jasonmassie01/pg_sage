package handoff

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// Use only a measured follow-up from the same review. Never turn historical growth,
// an unreadable table, or free text from a model into an instruction to run VACUUM.
func (b Brief) maintenance(v *coordinator.View, now time.Time) Brief {
	for _, stage := range v.Stages {
		if stage.Name != "vacuum_debt" || stage.State != "done" {
			continue
		}
		var s coordinator.Signal
		if json.Unmarshal(stage.Output, &s) != nil || s.Topic != stage.Name ||
			s.State != "rising" || s.Source != "autovacuum.json" {
			return b
		}
		table, ok := strings.CutPrefix(s.Evidence, "table/av/")
		if !ok || !tableName.MatchString(table) || !comparable(s.Current, now) {
			return b
		}
		c := s.Current
		if c.State == "blocked" && c.Active != nil && *c.Active &&
			c.WaitingForLock != nil && *c.WaitingForLock {
			return b.direct("operator", "inspect", "held", "Check a blocked vacuum",
				"At review, a worker waited for a lock on "+table+". Inspect the lock queue.")
		}
		if c.State == "current_pressure" && (c.Active == nil || !*c.Active) &&
			(c.WaitingForLock == nil || !*c.WaitingForLock) &&
			float32(*c.DeadRows) > float32(*c.Threshold) {
			next := "Check worker availability and old transactions."
			if !*c.Automatic {
				next = "Confirm the maintenance owner. Routine autovacuum is disabled."
			}
			return b.direct("operator", "inspect", "held", "Check vacuum pressure",
				"At review, "+table+" exceeded its dead-row trigger. "+next)
		}
		return b
	}
	return b
}

var tableName = regexp.MustCompile(`^[[:alnum:]_$-]{1,63}\.[[:alnum:]_$-]{1,63}$`)

func comparable(c *coordinator.VacuumCheck, now time.Time) bool {
	return c != nil && c.ObservedAt != nil && c.HistoryAt != nil && !c.HistoryAt.IsZero() &&
		c.ObservedAt.After(*c.HistoryAt) && c.ObservedAt.Sub(*c.HistoryAt) <= 48*time.Hour &&
		!c.ObservedAt.After(now) && c.DeadRows != nil && *c.DeadRows >= 0 &&
		c.Threshold != nil && *c.Threshold >= 0 && c.Automatic != nil
}
