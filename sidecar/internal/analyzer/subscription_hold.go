package analyzer

import (
	"context"
	"fmt"
)

// Held findings get no upsert. If the same subscription was renamed, old
// name-based advice could now target another object. Keep history, severity,
// timestamps and occurrence count intact. A fresh finding replaces this notice.
func (a *Analyzer) refreshHeldSubscriptionNames(ctx context.Context) error {
	cur := a.lastAnalyzed
	if cur == nil || a.pool == nil || !hasSubscriptions(cur, nil) ||
		!cur.CollectedAt.Equal(a.eval.evidenceAt()) {
		return nil
	}
	heldErrors := a.eval.kept("subscription_errors")
	heldLag := a.eval.kept("subscription_lag")
	if len(heldErrors) == 0 && len(heldLag) == 0 {
		return nil
	}
	names := map[string]string{}
	for _, s := range cur.Subscriptions {
		key := subscriptionKey(s)
		if s.OID != 0 && (heldErrors[key] || heldLag[key]) {
			names[key] = s.Name
		}
	}
	if len(names) == 0 {
		return nil
	}
	_, err := a.pool.Exec(ctx, `/* pg_sage analyzer */
        UPDATE sage.findings AS f
           SET title = 'Subscription ' || n.value || ' needs a fresh reading',
               detail = (f.detail - 'manual_sql' - 'approval_required') ||
                        jsonb_build_object('subscription', n.value, 'evidence_pending', true),
               recommendation = 'Check the renamed subscription after the next complete reading.'
          FROM jsonb_each_text($1::jsonb) AS n
         WHERE f.category IN ('subscription_errors','subscription_lag')
           AND f.status = 'open' AND f.object_identifier = n.key
           AND f.detail->>'subscription' IS DISTINCT FROM n.value`, names)
	if err != nil {
		return fmt.Errorf("update names on held subscription findings: %w", err)
	}
	return nil
}
