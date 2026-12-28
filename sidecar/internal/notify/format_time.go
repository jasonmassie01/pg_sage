package notify

import (
	"maps"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/words"
)

func (d *Dispatcher) installZone() *time.Location {
	d.policyMu.RLock()
	defer d.policyMu.RUnlock()
	if d.policy == nil || d.policy.loc == nil {
		return time.UTC
	}
	return d.policy.loc
}

// Complete the outgoing copy at send time. A quiet-hours hold, a policy
// change or a retry must not leave the previous delivery time on the event.
func (d *Dispatcher) forDelivery(ch Channel, e Event) Event {
	// A pending close from an older build can already contain the old
	// combined message that incorrectly described retirement as recovery.
	if e.identityRetired() {
		e = RetireFindingEvent(e)
	}
	zone := d.installZone()
	e = d.linkForDelivery(ch, e, zone)
	if ch.QuietTZ != "" {
		if loc, err := time.LoadLocation(ch.QuietTZ); err == nil {
			zone = loc
		}
	}
	switch ch.Type {
	case "slack", "pagerduty", "email", "telegram", "teams":
		e.sentAt = d.clock()
	default:
		return e
	}
	sent := words.AlertTime(e.sentAt, zone.String())
	switch ch.Type {
	case "pagerduty":
		e.Data = maps.Clone(e.Data)
		if e.Data == nil {
			e.Data = map[string]any{}
		}
		e.Data["sent_at_display"] = sent
	case "email", "telegram", "teams":
		e.Body = strings.TrimSpace(e.Body + "\n\nSent " + sent)
	}
	return e
}

func (e Event) deliveryTime() time.Time {
	if e.sentAt.IsZero() {
		return time.Now()
	}
	return e.sentAt
}
