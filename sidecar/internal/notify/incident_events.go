package notify

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pg-sage/sidecar/internal/signalid"
)

// IncidentInfo is the incident payload carried by incident events. It is
// a plain struct so notify stays independent of the rca package.
type IncidentInfo struct {
	ID                 string
	Database           string
	Severity           string
	RootCause          string
	Source             string
	SignalIDs          []string
	PreviousIncidentID string
	ResolvedBy         string
	Reason             string
}

// IncidentDetectedEvent is emitted once when a new incident is durably
// recorded. Severity follows the incident.
func IncidentDetectedEvent(info IncidentInfo) Event {
	return incidentEvent("incident_detected", "Incident detected",
		incidentSeverity(info.Severity), info)
}

// IncidentEscalatedEvent is emitted once when an incident escalates to
// critical.
func IncidentEscalatedEvent(info IncidentInfo) Event {
	return incidentEvent("incident_escalated", "Incident escalated",
		"critical", info)
}

// IncidentResolvedEvent is emitted once when an incident is resolved,
// automatically or by an operator. It keeps the incident severity so the
// same min_severity rule that delivered the detection also delivers the
// resolution, and it is a Resolve on the incident's key so PagerDuty
// closes the page instead of opening a new one (alerting-01).
func IncidentResolvedEvent(info IncidentInfo) Event {
	evt := incidentEvent("incident_resolved", "Incident resolved",
		incidentSeverity(info.Severity), info)
	evt.Resolve = true
	return evt
}

// incidentDedupKey is one incident's identity across its detected,
// escalated and resolved events: the database and the incident id, never
// the root-cause text, which changes. Without an id there is no stable
// identity, so the event keeps the generic EventDedupKey.
func incidentDedupKey(info IncidentInfo) string {
	if info.ID == "" {
		return ""
	}
	return "incident:" + info.Database + ":" + info.ID
}

func incidentSeverity(sev string) string {
	if _, ok := ValidSeverities[sev]; ok {
		return sev
	}
	return "warning"
}

func incidentEvent(typ, verb, severity string, info IncidentInfo) Event {
	body := fmt.Sprintf(
		"Database: %s\nIncident: %s\nSeverity: %s\nSource: %s\n"+
			"Signals: %s\nRoot cause: %s",
		info.Database, info.ID, info.Severity, info.Source,
		strings.Join(info.SignalIDs, ", "), info.RootCause)
	if typ != "incident_resolved" {
		if guidance := incidentGuidance(info.SignalIDs); guidance != "" {
			body += "\n" + guidance
		}
	}
	if info.PreviousIncidentID != "" {
		body += "\nRecurrence of: " + info.PreviousIncidentID
	}
	if info.ResolvedBy != "" {
		body += fmt.Sprintf("\nResolved by: %s\nReason: %s",
			info.ResolvedBy, info.Reason)
	}
	return Event{
		Type:     typ,
		Severity: severity,
		Subject:  fmt.Sprintf("%s: %s", verb, info.RootCause),
		Body:     body,
		DedupKey: incidentDedupKey(info),
		RefID:    info.ID,
		Data: map[string]any{
			"incident_id":          info.ID,
			"database":             info.Database,
			"severity":             info.Severity,
			"root_cause":           info.RootCause,
			"source":               info.Source,
			"signal_ids":           info.SignalIDs,
			"previous_incident_id": info.PreviousIncidentID,
			"resolved_by":          info.ResolvedBy,
			"reason":               info.Reason,
		},
	}
}

// A recovery has no outstanding task. Prefer the specific cause over a
// secondary symptom, such as connection pressure behind a blocking lock.
func incidentGuidance(ids []string) string {
	has := func(id string) bool { return slices.Contains(ids, id) }
	switch {
	case has(signalid.LogDiskFull):
		return "New writes may fail. Check the full filesystem and restore free space."
	case has("disk_almost_full"):
		return "Some writes failed. Check free space and whether the host accepts writes."
	case has(signalid.LockContention):
		return "Waiting requests may time out. Check the blocking transaction and queued changes."
	case has(signalid.LogConnectionRefused):
		return "Postgres turned away new sessions. Check pool demand and slow down retries."
	case has(signalid.ConnectionsHigh):
		return "Little room remains for new sessions. Check pool use and idle transactions."
	case has("slot_stalled"):
		return "Retained WAL can fill storage. Check the consumer and its last confirmed position."
	case has(signalid.LogReplicationSlotInactive):
		return "The consumer cannot resume from this slot. Check why it failed and plan a resync."
	case has("long_query"):
		return "This work occupies a session. Check its wait state and expected runtime."
	case has(signalid.LogStatementTimeout):
		return "The statement stopped at its limit. Check lock waits before retrying."
	case has(signalid.LogSlowQuery):
		return "The statement finished late. Compare its plan with a faster run."
	}
	return ""
}
