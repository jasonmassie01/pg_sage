package analyzer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Each channel can advance once it accepted the preceding transition.
// With no predecessor, all matching routes are eligible. A leased row's
// accepted list only grows, so the last predecessor covers all earlier ones.
// During a restart the previous finding may still say open until the new
// reading is reconciled. Only a successful write this cycle can confirm it.
// Allow dead sources through for cancellation so a close can follow them.
const claimNoticesSQL = `/* pg_sage analyzer */
WITH ready AS (
    SELECT n.id, prior.accepted_channels AS eligible FROM sage.subscription_notice n
    LEFT JOIN LATERAL (
        SELECT p.accepted_channels FROM sage.subscription_notice p
        WHERE p.database_name=n.database_name AND p.category=n.category
          AND p.object_identifier=n.object_identifier AND p.id<n.id
        ORDER BY p.id DESC LIMIT 1
    ) prior ON true
    WHERE n.database_name=$1
      AND (n.closing OR ($2::jsonb -> n.category) ? n.object_identifier
          OR NOT EXISTS (SELECT FROM sage.findings f WHERE f.id=n.finding_id
              AND f.created_at=n.finding_created_at AND f.status='open'))
      AND n.available_at<=statement_timestamp()
      AND (prior.accepted_channels IS NULL OR NOT prior.accepted_channels <@ n.accepted_channels)
    ORDER BY n.available_at,n.id LIMIT 32 FOR UPDATE OF n SKIP LOCKED
), leased AS (
    UPDATE sage.subscription_notice n
    SET available_at=statement_timestamp()+interval '30 seconds',attempt=n.attempt+1
    FROM ready WHERE n.id=ready.id RETURNING n.*,ready.eligible
)
SELECT n.id,n.attempt,n.finding_id,n.finding_created_at,n.category,n.object_identifier,
       n.title,n.severity,n.closing,n.retired,n.accepted_channels,n.eligible,
       COALESCE(f.status,''),COALESCE(f.object_type,''),COALESCE(f.detail,'{}'::jsonb)
FROM leased n LEFT JOIN sage.findings f ON f.id=n.finding_id AND f.created_at=n.finding_created_at
    AND f.category=n.category AND f.object_identifier=n.object_identifier
    AND f.severity=n.severity
ORDER BY n.id`

func readNotice(r pgx.CollectableRow) (subscriptionNotice, error) {
	var n subscriptionNotice
	f := &n.f
	err := r.Scan(&n.id, &n.attempt, &n.findingID, &n.created, &f.Category, &f.ObjectIdentifier,
		&f.Title, &f.Severity, &n.closing, &n.retired, &n.accepted, &n.eligible,
		&n.status, &f.ObjectType, &f.Detail)
	return n, err
}

// Run only after commit. Never hold a source connection across a dispatch.
// A stopped process leaves a lease. An explicit refusal releases it for the
// next pass and saves which channels have already made a decision.
func (a *Analyzer) relaySubscriptions(parent context.Context, current map[string][]string) error {
	if a.pool == nil || !a.alertsFindings() {
		return nil
	}
	// A failed review cannot authorize openings, including those deferred
	// before a peer won the revision. Committed closures still have proof.
	if a.eval != nil {
		if p := a.eval.subscriptions; p != nil && (p.superseded || p.loadErr != nil) {
			current = nil
		}
	}
	ctx, cancel := context.WithTimeout(parent, min(a.subscriptionLimit(), 5*time.Second))
	defer cancel()
	d, shared := a.dispatcher.(*notify.Dispatcher)
	if shared {
		owner, active := d.SubscriptionOwner(a.databaseName, a.pool)
		if !active {
			// Keep both openings and closures durable on the source until
			// this member owns the alias in the shared dispatcher.
			a.deferSubscriptionNotices(current)
			return nil
		}
		stop := context.AfterFunc(owner, cancel)
		defer stop()
	}
	return a.routeNotices(ctx, current, d)
}

func (a *Analyzer) routeNotices(ctx context.Context, current map[string][]string,
	d *notify.Dispatcher) error {
	rows, err := a.pool.Query(ctx, claimNoticesSQL, a.databaseName, current)
	if err != nil {
		return fmt.Errorf("claim subscription notices: %w", err)
	}
	pending, err := pgx.CollectRows(rows, readNotice)
	if err != nil {
		return fmt.Errorf("load subscription notices: %w", err)
	}
	var failures []error
	for _, n := range pending {
		if err := ctx.Err(); err != nil {
			return errors.Join(errors.Join(failures...), err)
		}
		attempt := n.schedule(ctx, a)
		// A restricted pass cannot acknowledge routes still waiting on
		// an earlier transition. Keep this notice for those owners.
		err = n.finish(ctx, a, attempt != nil || len(n.eligible) > 0)
		if attempt != nil || err != nil {
			failures = append(failures, fmt.Errorf("route subscription notice %d: %w",
				n.id, errors.Join(attempt, err)))
		}
	}
	if d != nil && len(current) != 0 {
		failures = append(failures, d.ResumeSubscriptionOpenings(ctx, a.databaseName, a.pool, current))
	}
	return errors.Join(failures...)
}

// A close can request a second pass with no opening identities. Preserve
// the openings this same cycle already verified for the first pass.
func (a *Analyzer) deferSubscriptionNotices(current map[string][]string) {
	if current != nil && a.eval != nil && a.eval.subscriptions != nil {
		a.eval.subscriptions.deferred = current
	}
}

// ResumeSubscriptionNotices runs once at acceptance. A newer review
// replaces the entire evaluation, including the set of eligible openings.
func (a *Analyzer) ResumeSubscriptionNotices(ctx context.Context) {
	if err := a.cycleMu.lockCtx(ctx); err != nil {
		return // This generation stopped while waiting for a review.
	}
	defer a.cycleMu.Unlock()
	// The previous process can owe closures even before the first snapshot.
	var current map[string][]string
	if a.eval != nil && a.eval.subscriptions != nil {
		current = a.eval.subscriptions.deferred
		a.eval.subscriptions.deferred = nil
	}
	if err := a.relaySubscriptions(ctx, current); err != nil && ctx.Err() == nil {
		a.logFn("ERROR", "relay subscription notices for %q at activation: %v", a.databaseName, err)
	}
	a.resumeDirect(ctx)
}

func (n subscriptionNotice) finish(ctx context.Context, a *Analyzer, retry bool) error {
	query := `/* pg_sage analyzer */ DELETE FROM sage.subscription_notice
	    WHERE id=$1 AND attempt=$2`
	args := []any{n.id, n.attempt}
	if retry {
		query = `/* pg_sage analyzer */ UPDATE sage.subscription_notice
		    SET accepted_channels=COALESCE($3::integer[],'{}'),available_at=statement_timestamp()
		    WHERE id=$1 AND attempt=$2`
		args = append(args, n.accepted)
	}
	tag, err := a.pool.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("record routing result: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("subscription notice lease changed")
	}
	return nil
}
