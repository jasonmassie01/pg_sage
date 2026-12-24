package notify

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
)

// Scope is enforced twice. If a channel is narrowed while an item is in
// flight, a future outbox attempt cannot deliver the old fleet-wide text.
func channelEvent(ch Channel, e Event) (Event, bool) {
	if _, grouped := e.Data["reach_names"]; grouped {
		return scopedReach(ch, e)
	}
	if e.Type == "test" || len(ch.Databases) == 0 {
		if _, ok := e.Data["weekly_parts"]; ok {
			e.Data = maps.Clone(e.Data)
			delete(e.Data, "weekly_parts")
		}
		return e, true
	}
	if e.Type == "summary" {
		names, ok := e.Data["summary_names"].(map[string]any)
		if !ok {
			return Event{}, false
		}
		for name := range names {
			if !slices.Contains(ch.Databases, name) {
				return Event{}, false
			}
		}
		return e, true
	}
	db := eventDatabase(e)
	if db != "" && db != "all" && slices.Contains(ch.Databases, db) {
		return e, true
	}
	if e.Type != EventDigestReady || db != "all" {
		return Event{}, false
	}
	parts, _ := e.Data["weekly_parts"].(map[string]any)
	var names, lines []string
	for _, name := range ch.Databases {
		if body, ok := parts[name].(string); ok && body != "" {
			names = append(names, name)
			lines = append(lines, body)
		}
	}
	if len(names) == 0 {
		return Event{}, false
	}
	db = "all"
	if len(names) == 1 {
		db = names[0]
	}
	e.Subject = "Weekly note for " + strings.Join(names, ", ")
	e.Body = strings.Join(lines, "\n")
	e.Data = map[string]any{"database": db, "weekly_note": true, "digest_hash": e.Data["digest_hash"]}
	return e, true
}

// TestDestination sends only a fixed test. Validation and the same target
// policy as a saved channel are enforced before entering this method.
// There is no channel id yet, so nothing is written to the delivery log.
func (d *Dispatcher) TestDestination(ctx context.Context, ch Channel) error {
	sender, ok := d.senders[ch.Type]
	if !ok || IsTicketIntegration(ch.Type) {
		return errors.New("unsupported test channel")
	}
	e := Event{Type: "test", Severity: "info", Subject: "pg_sage test notification",
		Body: "This is a test. No database changes were made.", Data: map[string]any{"test": true}}
	return sender.Send(ctx, ch, d.forDelivery(ch, e))
}
