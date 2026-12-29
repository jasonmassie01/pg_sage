package analyzer

import (
	"context"

	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/notify"
)

// findingAlerter is a dispatcher that throttles finding alerts itself
// (notify's outbox state: cooldown, quiet hours, reminders).
type findingAlerter interface {
	AlertsFindings() bool
}

func (a *Analyzer) alertsFindings() bool {
	fa, ok := a.dispatcher.(findingAlerter)
	return ok && fa.AlertsFindings()
}

// dispatchFindingAlerts sends finding_opened for every finding that
// opened, reopened or escalated this cycle, at any severity (alerting-06).
func (a *Analyzer) dispatchFindingAlerts(ctx context.Context, res UpsertResult) {
	if a.dispatcher == nil || !a.alertsFindings() {
		return
	}
	for _, list := range [][]Finding{res.Opened, res.Reopened, res.Escalated} {
		for _, f := range list {
			if subscriptionCategory(f.Category) && a.eval != nil &&
				a.eval.subscriptions != nil && a.eval.subscriptions.notify {
				continue // The source transaction queued this transition.
			}
			evt := a.findingEvent(f)
			if err := a.dispatcher.Dispatch(ctx, evt); err != nil {
				a.logFn("ERROR", "finding alert dispatch %s/%s: %v",
					f.Category, f.ObjectIdentifier, err)
			}
		}
	}
}

func (a *Analyzer) findingEvent(f Finding) notify.Event {
	detail, _ := SubscriptionReport(f.Category, f.Detail)
	view := card.FromFact(card.Fact{
		ID:           card.FindingID(a.databaseName, f.Category, f.ObjectType, f.ObjectIdentifier, f.RuleID),
		DatabaseName: a.databaseName, Title: f.Title, Severity: f.Severity, Category: f.Category,
		Object: f.ObjectIdentifier, Detail: detail,
	})
	evt := notify.FindingOpenedEvent(view.Title, view.Effect, a.databaseName,
		f.Category, f.ObjectIdentifier, f.Severity)
	evt.Card = &view
	return evt
}

// closureEvent retains the original routing, deduplication and resolve
// contract. A retired key closes its page without asserting recovery.
func (c ClearedFinding) closureEvent(evt notify.Event) notify.Event {
	if c.Retired {
		evt.Subject = "Retired alert for " + c.ObjectIdentifier
		evt.Body = "The monitored identity changed. Recovery remains unverified."
		evt.Data["title"] = evt.Subject
		evt.Data["detail"] = evt.Body
		evt.Data["resolution"] = "identity_retired"
	}
	return evt
}

// dispatchFindingResolved sends finding_resolved for every cleared
// finding; the alert state sends it only to channels that were alerted.
func (a *Analyzer) dispatchFindingResolved(ctx context.Context, cleared []ClearedFinding) {
	if a.dispatcher == nil || !a.alertsFindings() {
		return
	}
	for _, c := range cleared {
		evt := notify.FindingResolvedEvent(c.Title, a.databaseName, c.Category,
			c.ObjectIdentifier, c.Severity)
		if err := a.dispatcher.Dispatch(ctx, c.closureEvent(evt)); err != nil {
			a.logFn("ERROR", "finding resolve dispatch %s/%s: %v",
				c.Category, c.ObjectIdentifier, err)
		}
	}
}
