package analyzer

import (
	"context"
	"fmt"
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
)
INSERT INTO sage.subscription_notice
    (database_name, category, object_identifier, finding_id, finding_created_at,
     title, severity, closing, retired)
SELECT $3, category, object_identifier, id, created_at, title, severity, true, retired
FROM closed ORDER BY id`

// The source cannot rediscover a resolved finding on the next review.
// Commit both recoveries and retirements with their per-channel retry notice.
func (a *Analyzer) closeUpgradeFindings(ctx context.Context, active map[string]bool) error {
	observed := a.eval.observedIdentities(upgradeReadiness)
	bounded, cancel := context.WithTimeout(ctx, a.subscriptionLimit())
	defer cancel()
	tag, err := a.pool.Exec(bounded, closeUpgradeFindingsSQL, active, observed,
		a.databaseName, observed != nil)
	if err != nil {
		return fmt.Errorf("close upgrade findings: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	return a.relaySubscriptions(ctx, nil)
}
