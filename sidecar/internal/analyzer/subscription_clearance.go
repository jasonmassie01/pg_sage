package analyzer

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Withdraw invalid advice and decide which open rows may close in one
// transaction. A competing inventory makes this entire decision obsolete.
// No notification, model or other finding family runs under that lock.
func (a *Analyzer) closeSubscriptions(ctx context.Context, evidence subscriptionEvidence,
	evaluated map[string]bool) error {
	delete(evaluated, "subscription_errors")
	delete(evaluated, "subscription_lag")
	changes := a.eval.subscriptions
	if changes.quietFailed {
		return nil // The failed checkpoint write already reported its error.
	}
	var closed []ClearedFinding
	err := changes.transaction(ctx, a.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := evidence.withdrawUnverified(ctx, tx); err != nil {
			return err
		}
		if len(evidence.observed) == 0 {
			return nil
		}
		var err error
		closed, err = evidence.close(ctx, tx, changes)
		return err
	})
	if err != nil {
		return fmt.Errorf("reconcile subscription evidence: %w", err)
	}
	if changes.notify && len(closed) > 0 {
		return a.relaySubscriptions(ctx, true)
	}
	if !a.alertsFindings() {
		a.dispatchResolvedCritical(ctx, closed)
	}
	return nil
}

func (p subscriptionEvidence) close(ctx context.Context, tx pgx.Tx,
	changes *subscriptionChanges) ([]ClearedFinding, error) {
	rows, err := tx.Query(ctx, closeSubscriptionsSQL, p.observed, p.verified, p.held,
		changes.database, changes.notify)
	if err != nil {
		return nil, fmt.Errorf("close subscription findings: %w", err)
	}
	defer rows.Close()
	var closed []ClearedFinding
	for rows.Next() {
		var c ClearedFinding
		err := rows.Scan(&c.Category, &c.ObjectIdentifier, &c.Severity, &c.Title, &c.Retired)
		if err != nil {
			return nil, fmt.Errorf("read subscription closure: %w", err)
		}
		closed = append(closed, c)
	}
	return closed, rows.Err()
}

// $1 contains only the categories with a complete inventory. Missing
// identities retire without claiming recovery. Confirmed problems ($2)
// and undecided identities ($3) stay open. A concurrent suppression wins.
const retiredSubscription = `NOT COALESCE(($1::jsonb -> f.category) ? f.object_identifier,false)`

const closeSubscriptionsSQL = `/* pg_sage analyzer */
WITH closed AS (
    UPDATE sage.findings AS f SET status='resolved', resolved_at=now(),
        detail=CASE WHEN ` + retiredSubscription + ` THEN
            f.detail || '{"resolution":"identity_retired"}'::jsonb ELSE f.detail END
    WHERE f.category IN ('subscription_errors','subscription_lag') AND f.status='open'
      AND $1::jsonb ? f.category
      AND NOT COALESCE(($2::jsonb -> f.category) ? f.object_identifier,false)
      AND NOT COALESCE(($3::jsonb -> f.category) ? f.object_identifier,false)
    RETURNING f.id, f.created_at, f.category, f.object_identifier, f.severity, f.title,
              ` + retiredSubscription + ` AS retired
), saved AS (
    INSERT INTO sage.subscription_notice
        (database_name, category, object_identifier, finding_id, finding_created_at,
         title, severity, closing, retired)
    SELECT $4, category, object_identifier, id, created_at, title, severity, true, retired
    FROM closed WHERE $5
)
SELECT category, object_identifier, severity, title, retired FROM closed`

// A failure on one identity cannot make a committed peer unverified.
// Keep the failed identity out of resolution and strip its proposed action
// from the copy published to readers.
func (a *Analyzer) holdFailedSubscriptions(failed, published []Finding) {
	if a.eval == nil || len(failed) == 0 {
		return
	}
	for _, f := range failed {
		if subscriptionCategory(f.Category) {
			a.eval.keep(f.Category, f.ObjectIdentifier)
		}
	}
	for i := range published {
		f := &published[i]
		if subscriptionCategory(f.Category) && a.eval.kept(f.Category)[f.ObjectIdentifier] {
			pendingSubscription(f)
		}
	}
}

func pendingSubscription(f *Finding) {
	view, advice := SubscriptionReport(f.Category, f.Detail)
	if advice == "" {
		return
	}
	if view == nil {
		view = map[string]any{}
	}
	view["evidence_pending"] = true
	f.Detail, f.Title = view, "Subscription (last observation)"
	f.Recommendation = pendingSubscriptionAdvice
	f.RecommendedSQL, f.RollbackSQL = "", ""
}
