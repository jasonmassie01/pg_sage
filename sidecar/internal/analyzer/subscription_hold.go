package analyzer

import (
	"context"
	"fmt"
	"maps"
)

// Held and suppressed findings bypass the upsert. Keep their history, severity,
// suppression, timestamps and occurrence counts. Invalidate name-based commands
// after a rename or deletion. Fresh evidence can replace the notice via upsert.
func (a *Analyzer) reconcileSubscriptionNames(ctx context.Context) error {
	cur := a.lastAnalyzed
	if cur == nil || a.pool == nil || !hasSubscriptions(cur, nil) ||
		!cur.CollectedAt.Equal(a.eval.evidenceAt()) {
		return nil
	}
	names := make(map[string]string, len(cur.Subscriptions))
	for _, s := range cur.Subscriptions {
		if s.OID != 0 {
			names[subscriptionKey(s)] = s.Name
		}
	}
	if a.subscriptionNames != nil && maps.Equal(a.subscriptionNames, names) {
		return nil
	}
	if _, err := a.pool.Exec(ctx, reconcileSubscriptionNamesSQL, names); err != nil {
		return fmt.Errorf("retire unverified subscription advice: %w", err)
	}
	a.subscriptionNames = names
	return nil
}

// The first complete read after startup also clears legacy suppressed commands.
// Historical names survive deletion as last-known metadata only.
const reconcileSubscriptionNamesSQL = `/* pg_sage analyzer */
    UPDATE sage.findings AS f
       SET title = COALESCE('Subscription ' || ($1::jsonb ->> f.object_identifier),
                            'Subscription') || ' needs a fresh reading',
           detail = (f.detail - 'manual_sql' - 'approval_required') ||
               jsonb_build_object('evidence_pending', true, 'subscription',
                   COALESCE($1::jsonb ->> f.object_identifier, f.detail->>'subscription')),
           recommendation = 'Check the subscription after the next complete reading.'
     WHERE f.category IN ('subscription_errors','subscription_lag')
       AND f.status IN ('open','suppressed')
       AND ((f.status='suppressed' AND (f.detail ? 'manual_sql' OR f.detail ? 'approval_required'))
            OR ($1::jsonb ? f.object_identifier AND
                f.detail->>'subscription' IS DISTINCT FROM ($1::jsonb ->> f.object_identifier)))`
