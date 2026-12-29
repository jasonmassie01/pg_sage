package analyzer

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/notify"
)

// A prepared or displaced member still has a working source connection.
// Only the published member may change routes in the shared control store.
// Non-outbox dispatchers do not participate in runtime publication.
func (a *Analyzer) dispatchDirect(ctx context.Context, e notify.Event) error {
	d, shared := a.dispatcher.(*notify.Dispatcher)
	if !shared || !d.AlertsFindings() {
		return a.dispatcher.Dispatch(ctx, e)
	}
	return a.publishDirect(ctx, d, e, false)
}

func (a *Analyzer) resumeDirect(ctx context.Context) {
	d, shared := a.dispatcher.(*notify.Dispatcher)
	if !shared || len(a.deferredAlerts) == 0 {
		return
	}
	if _, active := d.SubscriptionOwner(a.databaseName, a.pool); !active {
		return
	}
	pending := a.deferredAlerts
	a.deferredAlerts = nil
	for _, e := range pending {
		if err := a.publishDirect(ctx, d, e, true); err != nil && ctx.Err() == nil {
			a.logFn("ERROR", "replay %s for %q: %v", e.Type, a.databaseName, err)
		}
	}
}

func (a *Analyzer) publishDirect(parent context.Context, d *notify.Dispatcher,
	e notify.Event, replay bool) error {
	owner, active := d.SubscriptionOwner(a.databaseName, a.pool)
	if !active {
		a.deferredAlerts = append(a.deferredAlerts, e)
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(owner, cancel)
	defer stop()
	if e.Type == "finding_opened" && (replay || e.Data["category"] == upgradeReadiness) {
		current, err := a.currentOpening(ctx, e)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // Closed, suppressed or superseded before publication.
		}
		if err != nil {
			a.deferredAlerts = append(a.deferredAlerts, e)
			return fmt.Errorf("read current finding for delivery: %w", err)
		}
		e = current
	}
	if _, active := d.SubscriptionOwner(a.databaseName, a.pool); !active {
		a.deferredAlerts = append(a.deferredAlerts, e)
		return nil
	}
	return d.Dispatch(ctx, e)
}

// Replay the latest open finding, never the old card from preparation.
// An upgrade route also needs the same source identity as its retirement.
func (a *Analyzer) currentOpening(parent context.Context, e notify.Event) (notify.Event, error) {
	ctx, cancel := context.WithTimeout(parent, a.subscriptionLimit())
	defer cancel()
	var n subscriptionNotice
	f := &n.f
	err := a.pool.QueryRow(ctx, `/* pg_sage analyzer */
	    SELECT id, created_at, category, object_identifier, title, severity,
	           COALESCE(object_type,''), COALESCE(detail,'{}'::jsonb), COALESCE(rule_id,'')
	    FROM sage.findings WHERE category=$1 AND object_identifier=$2
	        AND severity=$3 AND status='open'`,
		e.Data["category"], e.Data["object"], e.Severity).Scan(&n.findingID, &n.created,
		&f.Category, &f.ObjectIdentifier, &f.Title, &f.Severity, &f.ObjectType, &f.Detail, &f.RuleID)
	if err != nil {
		return notify.Event{}, err
	}
	if f.Category == upgradeReadiness {
		return n.event(a), nil
	}
	return a.findingEvent(*f), nil
}
