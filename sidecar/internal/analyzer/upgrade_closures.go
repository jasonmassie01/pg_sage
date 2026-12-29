package analyzer

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const upgradeReadiness = "upgrade_readiness"

// A complete but empty inventory means the upgrade finished. Only
// identities missing from a complete inventory leave monitoring scope.
// A peer's suppression or earlier resolution wins at the row lock.
const retiredUpgrade = `($4::boolean AND NOT ($2::jsonb ? f.object_identifier))`

const closeUpgradeFindingsSQL = `/* pg_sage analyzer */
WITH closed AS (
    UPDATE sage.findings f SET status='resolved', resolved_at=now(),
        detail=CASE WHEN ` + retiredUpgrade + ` THEN
            COALESCE(f.detail,'{}'::jsonb) || '{"resolution":"identity_retired"}'::jsonb
            ELSE f.detail END
    WHERE f.category='upgrade_readiness' AND f.status='open'
      AND NOT ($1::jsonb ? f.object_identifier)
    RETURNING f.id, f.created_at, f.category, f.object_identifier, f.title, f.severity,
              ` + retiredUpgrade + ` AS retired
), saved AS (
    INSERT INTO sage.subscription_notice
        (database_name, category, object_identifier, finding_id, finding_created_at,
         title, severity, closing, retired)
    SELECT $3, category, object_identifier, id, created_at, title, severity, true, true
    FROM closed WHERE retired
)
SELECT id, created_at, category, object_identifier, title, severity, retired
FROM closed ORDER BY id`

// Persist retirements with the source transition, just like prior-major
// retirements. An observed recovery still uses the normal resolve message.
func (a *Analyzer) closeUpgradeFindings(ctx context.Context, active map[string]bool) error {
	observed := a.eval.observedIdentities(upgradeReadiness)
	bounded, cancel := context.WithTimeout(ctx, a.subscriptionLimit())
	defer cancel()
	rows, err := a.pool.Query(bounded, closeUpgradeFindingsSQL, active, observed,
		a.databaseName, observed != nil)
	if err != nil {
		return fmt.Errorf("close upgrade findings: %w", err)
	}
	closed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (subscriptionNotice, error) {
		n := subscriptionNotice{closing: true}
		err := row.Scan(&n.findingID, &n.created, &n.f.Category, &n.f.ObjectIdentifier,
			&n.f.Title, &n.f.Severity, &n.retired)
		return n, err
	})
	if err != nil {
		return fmt.Errorf("read closed upgrade findings: %w", err)
	}
	pending := false
	var result error
	for _, n := range closed {
		if n.retired {
			pending = true
			continue
		}
		result = errors.Join(result, a.dispatcher.Dispatch(ctx, n.event(a)))
	}
	if pending {
		result = errors.Join(result, a.relaySubscriptions(ctx, nil))
	}
	return result
}
