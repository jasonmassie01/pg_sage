package notify

import (
	"strconv"
	"time"
)

// The analyzer supplies both fields as strings. Compare the creation
// instant as a time, since different offsets can describe the same finding.
func subscriptionStamp(e Event) (SubscriptionReading, bool) {
	raw, _ := e.Data["finding_id"].(string)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return SubscriptionReading{}, false
	}
	stamp, _ := e.Data["finding_created_at"].(string)
	at, err := time.Parse(time.RFC3339Nano, stamp)
	return SubscriptionReading{ID: id, CreatedAt: at}, err == nil && !at.IsZero()
}

// Historical openings had no finding stamp. Once the channel knows an
// episode, an unrelated closure or stale claim cannot retire it.
func sameSubscriptionEpisode(opening, e Event) bool {
	category, _ := e.Data["category"].(string)
	if category == "upgrade_readiness" {
		return matchesOpeningFields(opening, e)
	}
	_, id := opening.Data["finding_id"]
	_, created := opening.Data["finding_created_at"]
	if !SubscriptionCategory(category) || !id && !created {
		return true
	}
	target, valid := subscriptionStamp(e)
	return valid && target.matches(opening)
}

// Older upgrade openings can have neither field, or just the finding ID.
// Require every field actually present on the channel's opening.
func matchesOpeningFields(opening, e Event) bool {
	for _, field := range []string{"finding_id", "finding_created_at"} {
		if raw, present := opening.Data[field]; present {
			stamp, ok := raw.(string)
			if !ok || stamp == "" || e.Data[field] != stamp {
				return false
			}
		}
	}
	return true
}

// Two databases can have the same subscriber or upgrade key under an alias.
// Decide under the channel lock, before suppressing equal severities.
func (p AlertPolicy) subscriptionChange(st *NotifyState, e Event, now time.Time) (Decision, bool) {
	if e.returningSubscription && !interruptedOn(st, e, now) {
		return suppressed("subscription opening no longer owed"), true
	}
	category, _ := e.Data["category"].(string)
	if st == nil || !st.Open || !Throttled(e.Type) ||
		(!SubscriptionCategory(category) && category != "upgrade_readiness") {
		return Decision{}, false
	}
	opening, err := decodeEvent(st.Payload)
	if err != nil || opening.Resolve || opening.DedupKey != e.DedupKey {
		return suppressed("unrecognized finding opening"), true
	}
	if sameSubscriptionEpisode(opening, e) {
		return Decision{}, false
	}
	if _, valid := subscriptionStamp(e); e.Resolve || !valid {
		return suppressed("different finding episode"), true
	}
	d := p.at(e.Severity, now)
	d.CancelPending, d.newEpisode = true, true
	return d, true
}
