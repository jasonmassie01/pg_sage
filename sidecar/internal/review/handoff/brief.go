// Package handoff converts a scoped investigation and its current plan receipt
// into read-only guidance. No model text or generated operation is an input.
package handoff

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// Brief uses decimal IDs even for small records so clients need no bigint conversion.
// CheckAt describes a scheduled observation or the cutoff for a pending decision.
// A task describes who should respond. It never grants permission to do so.
type Brief struct {
	Database   string      `json:"database"`
	RunID      string      `json:"run_id"`
	Owner      string      `json:"owner"`
	Task       string      `json:"task"`
	Change     string      `json:"change"`
	Heading    string      `json:"heading"`
	Detail     string      `json:"detail"`
	CheckAt    *time.Time  `json:"check_at,omitempty"`
	CheckLabel string      `json:"check_label,omitempty"`
	PlanID     string      `json:"plan_id,omitempty"`
	ActionID   string      `json:"action_id,omitempty"`
	QueueID    string      `json:"queue_id,omitempty"`
	Target     string      `json:"target,omitempty"`
	Columns    []string    `json:"columns,omitempty"`
	Comparison *Comparison `json:"comparison,omitempty"`
	Missing    string      `json:"missing,omitempty"`
}

func (b Brief) direct(owner, task, change, title, detail string) Brief {
	b.Owner, b.Task, b.Change = owner, task, change
	b.Heading, b.Detail = title, detail
	if b.Comparison != nil && (change != "held" && change != "pending" ||
		task != "inspect" && task != "review") {
		b.Comparison.Check = ""
	}
	return b
}

func (b Brief) timed(label string, when time.Time) Brief {
	stamp := when.UTC()
	b.CheckAt, b.CheckLabel = &stamp, label
	return b
}

// Build summarizes only this saved run. The caller supplies the authorized database,
// the view with its scoped bridge link, and the read time for expiring decisions.
func Build(database string, v *coordinator.View, now time.Time) Brief {
	b := decision(database, v, now)
	if b.Task == "none" && b.Change == "held" && v.State == "concluded" && v.Plan == nil {
		b = b.maintenance(v, now)
	}
	return b.withClone(v, now)
}

func decision(database string, v *coordinator.View, now time.Time) Brief {
	if database == "" || v == nil || v.RunID <= 0 ||
		(v.RunIDText != "" && v.RunIDText != decimal(v.RunID)) {
		return Brief{}.direct("operator", "refresh", "unknown", "Refresh the investigation",
			"The review and its database could not be identified.")
	}
	b := Brief{Database: database, RunID: decimal(v.RunID)}
	b.Comparison, b.Missing = compare(v.Discovery, now)
	if v.Plan != nil {
		return b.withPlan(v, now)
	}
	switch v.State {
	case "waiting_operator", "waiting_observation", "queued", "investigating":
		return b.active(v, now)
	case "expired":
		return b.stale("The investigation reached its deadline.")
	case "cancelled":
		return b.direct("none", "none", "held", "Investigation cancelled",
			"No action is due for this investigation. Other plans are separate.")
	case "failed", "inconclusive":
		return b.incomplete(v)
	case "concluded":
		return b.advice(v)
	default:
		return b.uncertain()
	}
}

func (b Brief) stale(why string) Brief {
	return b.direct("operator", "refresh", "held", "Get a fresh review",
		why+" Open Latest review and compare the current query and target before proceeding.")
}

func (b Brief) active(v *coordinator.View, now time.Time) Brief {
	if !v.Deadline.IsZero() && !v.Deadline.After(now) {
		return b.stale("The review has reached its deadline.")
	}
	if v.State == "waiting_operator" {
		return b.direct("admin", "review", "held", "Decide whether to resume",
			"Review paused. Confirm the reason with the administrator who paused it "+
				"before resuming or cancelling in Latest review.")
	}
	if v.State == "queued" && v.Discovery.Pilot != nil && v.Discovery.Pilot.BlockedByLock() {
		return b.lockWait(v, now)
	}
	if v.State != "waiting_observation" {
		return b.direct("pg_sage", "observe", "held", "Investigation in progress",
			"The service is handling this review. No intervention is due yet.")
	}
	if v.NextWake == nil || (!v.Deadline.IsZero() && v.NextWake.After(v.Deadline)) {
		return b.direct("operator", "inspect", "held", "Check the observation schedule",
			"No next check is confirmed before the deadline. Inspect the collector and scheduler.")
	}
	if c := v.Observation; c != nil && c.Collection != nil && c.Collection.State == "expired" {
		return b.stale("The collection has expired.")
	}
	if now.Sub(*v.NextWake) > 15*time.Minute {
		return b.direct("operator", "inspect", "held", "The observation is overdue",
			"Check the scheduler and collection history before starting another review.").
			timed("Check was due", *v.NextWake)
	}
	detail := "pg_sage will check existing query history again. You can leave this page."
	if o := v.Observation; o != nil && o.Collection != nil && o.RequiredHours > 0 {
		n := o.Collection.ObservedHours
		if n >= 0 && n <= o.RequiredHours {
			detail = fmt.Sprintf("%d of %d hours observed. %s", n, o.RequiredHours, detail)
		}
	}
	return b.direct("pg_sage", "observe", "held", "Waiting for enough query history", detail).
		timed("Next check due", *v.NextWake)
}

// Only typed stage fields can influence advice. In particular a retryable read
// failure is not confirmation that a future worker has been scheduled.
func stageCode(v *coordinator.View, name string) string {
	for _, stage := range v.Stages {
		if stage.Name != name {
			continue
		}
		var fields struct {
			Error string `json:"error_class"`
			Skip  string `json:"skip_code"`
		}
		if json.Unmarshal(stage.Output, &fields) != nil {
			return ""
		}
		if stage.State == "failed" {
			return fields.Error
		}
		if stage.State == "skipped" {
			return fields.Skip
		}
	}
	return ""
}

func (b Brief) incomplete(v *coordinator.View) Brief {
	if hasStage(v, "lock_result", "partial") {
		return b.stale("The measurements or target changed before the lock recheck.")
	}
	detail := "Inspect the first unsuccessful stage and its evidence before repeating the review."
	switch stageCode(v, "failure") {
	case "permission_denied":
		detail = "Check the review role's read permissions for the failed stage."
	case "connection":
		detail = "Check the database connection and collector history before repeating the review."
	case "timeout", "lock_unavailable":
		detail = "Check blocking sessions and the read time limit. No retry is confirmed."
	case "missing_dependency":
		detail = "Check the required view, extension and schema version for the failed stage."
	case "budget":
		detail = "Check the remaining review budget and stages. No retry is confirmed."
	}
	if stageCode(v, "discovery") == "disabled" {
		detail = "Query discovery is disabled. Check the report and review configuration."
	}
	return b.direct("operator", "inspect", "held", failureTitle(v), detail)
}

func failureTitle(v *coordinator.View) string {
	for _, s := range v.Stages {
		if s.Name != "failure" || s.State != "failed" {
			continue
		}
		var fields struct {
			Phase string `json:"phase"`
		}
		if json.Unmarshal(s.Output, &fields) != nil {
			break
		}
		switch fields.Phase {
		case "discovery":
			if stageCode(v, "failure") == "connection" {
				return "Query discovery could not connect at review time"
			}
			return "Check why query discovery stopped"
		case "pack":
			return "Check why evidence collection stopped"
		case "model", "model_pass":
			return "Check why model review stopped"
		case "experiment":
			return "Check the interrupted clone experiment"
		case "lock recheck":
			return "Inspect the interrupted lock check"
		}
	}
	return "Check why the review stopped"
}

func hasStage(v *coordinator.View, name, state string) bool {
	for _, s := range v.Stages {
		if s.Name == name && s.State == state {
			return true
		}
	}
	return false
}

func (b Brief) contention(p *coordinator.Pilot) (Brief, string) {
	if !b.matches(p) || !p.BlockedByLock() || !p.Conflict.Matches(p) {
		return b, ""
	}
	x := p.Conflict
	if x.Held < 0 || x.Queued < 0 || x.Held+x.Queued <= 0 {
		return b, ""
	}
	b.Target = x.Target
	for _, k := range x.Keys {
		b.Columns = append(b.Columns, k.Name)
	}
	return b, fmt.Sprintf("At review, %d held and %d queued. ", x.Held, x.Queued)
}

func (b Brief) lockWait(v *coordinator.View, now time.Time) Brief {
	scoped, counts := b.contention(v.Discovery.Pilot)
	if counts == "" || !v.HasLockCheckReceipt() {
		why := "The saved request cannot confirm a retry for this target. "
		for _, s := range v.Stages {
			if s.Name == "lock_started" || s.Name == "lock_result" {
				why = "The one-time check already started. No further retry is confirmed. "
				break
			}
		}
		return b.direct("operator", "inspect", "held", "Check the retry status",
			why+"Inspect the scheduler and blockers now.")
	}
	elapsed := now.Sub(*v.NextWake)
	if elapsed > 15*time.Minute {
		ago := fmt.Sprintf("The check was due %d min ago. ", int(elapsed/time.Minute))
		return scoped.direct("operator", "inspect", "held", "Lock check overdue",
			counts+ago+"Inspect the scheduler and blockers now.")
	}
	title := "Wait for one automatic lock check"
	if elapsed >= 0 {
		title = "The scheduled lock check is due"
	}
	return scoped.direct("pg_sage", "observe", "held", title,
		counts+"One recheck is scheduled for this query and target. It cannot approve a change.").
		timed("Recheck due", *v.NextWake)
}
