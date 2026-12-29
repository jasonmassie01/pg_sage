package notify

import (
	"time"

	"github.com/pg-sage/sidecar/internal/card"
)

// Channel represents a notification delivery channel.
type Channel struct {
	Databases []string          `json:"databases,omitempty"`
	ID        int               `json:"id"`
	Name      string            `json:"name"`
	Type      string            `json:"type"`
	Config    map[string]string `json:"config"`
	Enabled   bool              `json:"enabled"`
	// ManagedBy is "config" for a channel the alerting reconciler owns
	// (alerting-06b), else "api" (or empty where not read).
	ManagedBy string `json:"managed_by,omitempty"`
	// QuietStart, QuietEnd (HH:MM) and QuietTZ are the channel's own
	// quiet hours (ux-09b); empty keeps the global alerting pair.
	QuietStart string `json:"quiet_hours_start,omitempty"`
	QuietEnd   string `json:"quiet_hours_end,omitempty"`
	QuietTZ    string `json:"quiet_hours_timezone,omitempty"`
}

// Rule maps events to channels with severity filtering.
type Rule struct {
	ID          int    `json:"id"`
	ChannelID   int    `json:"channel_id"`
	Event       string `json:"event"`
	MinSeverity string `json:"min_severity"`
	Enabled     bool   `json:"enabled"`
	// ManagedBy is "config" for a rule the alerting reconciler owns.
	ManagedBy string `json:"managed_by,omitempty"`
	// DeliveryClass is page, ask or digest for a class rule (ux-09a);
	// empty for a legacy rule of one event type.
	DeliveryClass string `json:"delivery_class,omitempty"`
}

// Event is the payload dispatched through the notification system.
type Event struct {
	sentAt   time.Time  // delivery copy only, never part of the outbox payload
	Card     *card.Card `json:"card,omitempty"`
	Type     string     // event type
	Severity string     // info, warning, critical
	Subject  string
	Body     string
	Data     map[string]any // structured payload
	// DedupKey identifies the incident an event belongs to (e.g. one
	// finding). Empty = derived from type, database and subject.
	DedupKey string
	// Resolve marks a recovery notification for an earlier trigger with
	// the same DedupKey (PagerDuty "resolve", G7-B14).
	Resolve bool
	// RefID is the incident a delivery belongs to, recorded in
	// sage.notification_log.ref_id so a later follow-up finds the channels
	// the page reached (sre-08). Empty for events of no incident.
	RefID string
	// SkipChannels belongs to one in-memory retry, never to the outbox or its payload.
	SkipChannels map[int]bool `json:"-"`
	// OnlyChannels restricts one handoff to routes ready for the next transition.
	OnlyChannels map[int]bool `json:"-"`
	// A replay must still be owed under the channel lock.
	returningSubscription bool
}

// Incident routes must be complete so RCA can retry transient failures.
func (ev Event) incident() bool {
	switch ev.Type {
	case "incident_detected", "incident_escalated", "incident_resolved":
		return true
	}
	return false
}

// ValidEventTypes lists all supported event types.
var ValidEventTypes = map[string]bool{
	"action_executed":         true,
	"action_failed":           true,
	"approval_needed":         true,
	"finding_critical":        true,
	"finding_opened":          true,
	"finding_resolved":        true,
	"query_rewrite_suggested": true,
	"incident_detected":       true,
	"incident_escalated":      true,
	"incident_resolved":       true,
	"custodian_escalation":    true,
	"fact_expired":            true,
	"canary_interrupted":      true,
	EventDigestReady:          true,
}

// ValidSeverities lists all supported severity levels with numeric rank.
var ValidSeverities = map[string]int{
	"info":     0,
	"warning":  1,
	"critical": 2,
}

// EventSeverity is the fixed severity each event constructor emits.
// Rules whose min_severity exceeds it can never fire (G7-B06).
var EventSeverity = map[string]string{
	"action_executed":         "info",
	"action_failed":           "warning",
	"approval_needed":         "warning",
	"finding_critical":        "critical",
	"query_rewrite_suggested": "warning",
	"custodian_escalation":    "critical",
	"fact_expired":            "warning",
	"canary_interrupted":      "warning",
	EventDigestReady:          "info",
}

// DefaultMinSeverity is the min_severity a new rule for event gets when
// none is given: the event's own severity, so the rule always fires.
func DefaultMinSeverity(event string) string {
	if sev, ok := EventSeverity[event]; ok {
		return sev
	}
	if _, ok := variableSeverityEvents[event]; ok {
		return "warning"
	}
	return "info"
}

// variableSeverityEvents carry the severity of their subject (incident
// events follow the incident) and map to the highest severity they can
// be emitted with.
var variableSeverityEvents = map[string]string{
	"incident_detected":  "critical",
	"incident_escalated": "critical",
	"incident_resolved":  "critical",
	"finding_opened":     "critical",
	"finding_resolved":   "critical",
}

// maxEventSeverity returns the highest severity an event type can carry.
func maxEventSeverity(event string) (string, bool) {
	if sev, ok := EventSeverity[event]; ok {
		return sev, true
	}
	sev, ok := variableSeverityEvents[event]
	return sev, ok
}

// RuleCanFire reports whether a rule (event, minSeverity) can ever
// match an event of that type.
func RuleCanFire(event, minSeverity string) bool {
	sev, ok := maxEventSeverity(event)
	if !ok {
		return false
	}
	if _, known := ValidSeverities[minSeverity]; !known {
		return false
	}
	return SeverityMeetsMin(sev, minSeverity)
}

// SeverityMeetsMin returns true if sev >= minSev.
func SeverityMeetsMin(sev, minSev string) bool {
	return ValidSeverities[sev] >= ValidSeverities[minSev]
}
