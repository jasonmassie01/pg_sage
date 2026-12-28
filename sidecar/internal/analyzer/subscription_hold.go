package analyzer

import (
	"context"
	"errors"
	"fmt"
)

// The collector can fail before producing even a partial snapshot. Do
// not count a cycle, publish a new finding, or hide the original error.
func (a *Analyzer) holdSubscriptionCycle(ctx context.Context, cause error) error {
	a.anomalies.interruptWaitRuns()
	a.holdCachedSubscriptions()
	if a.pool != nil {
		if err := newSubscriptionEvidence().withdrawUnverified(ctx, a); err != nil {
			return errors.Join(cause, err)
		}
	}
	return cause
}

// Previously returned readings may share their detail maps. Replace the
// cached detail with a private copy instead of mutating a reader's data.
func (a *Analyzer) holdCachedSubscriptions() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.findings {
		f := &a.findings[i]
		view, advice := SubscriptionReport(f.Category, f.Detail)
		if advice == "" {
			continue
		}
		if view == nil {
			view = map[string]any{}
		}
		view["evidence_pending"] = true
		f.Detail, f.Title = view, "Subscription (last observation)"
		f.Recommendation = pendingSubscriptionAdvice
		f.RecommendedSQL, f.RollbackSQL = "", ""
	}
}

// The inventory, the open findings and the undecided identities are three
// different sets. Only an emitted, verified finding can retain action text.
// A known inventory may be empty. An absent one proves nothing.
type subscriptionEvidence struct {
	names    map[string]string
	verified map[string]map[string]bool
	held     map[string]map[string]bool
}

func newSubscriptionEvidence() subscriptionEvidence {
	return subscriptionEvidence{
		names:    map[string]string{},
		verified: map[string]map[string]bool{},
		held:     map[string]map[string]bool{},
	}
}

func (a *Analyzer) reconcileSubscriptions(ctx context.Context, published []Finding,
	evaluated map[string]bool, persisted bool) error {
	if a.pool == nil || (!a.eval.touched("subscription_errors") &&
		!a.eval.touched("subscription_lag")) {
		return nil
	}
	p := newSubscriptionEvidence()
	cur := a.lastAnalyzed
	if persisted && cur != nil && cur.CollectedAt.Equal(a.eval.evidenceAt()) &&
		hasSubscriptions(cur, nil) {
		p.observe(a, evaluated, published)
	}
	err := p.withdrawUnverified(ctx, a)
	// A missing inventory or a failed update cannot certify recovery.
	for _, cat := range []string{"subscription_errors", "subscription_lag"} {
		if _, observed := p.held[cat]; !observed || err != nil {
			delete(evaluated, cat)
		}
	}
	return err
}

func (p subscriptionEvidence) observe(a *Analyzer, evaluated map[string]bool, findings []Finding) {
	subs := a.lastAnalyzed.Subscriptions
	ids := make([]string, 0, len(subs))
	for _, s := range subs {
		key := subscriptionKey(s)
		ids = append(ids, key)
		p.names[key] = s.Name
	}
	for _, cat := range []string{"subscription_errors", "subscription_lag"} {
		if !evaluated[cat] {
			continue
		}
		a.eval.observeIdentities(cat, ids...)
		// A name-only alert may predate OID-aware monitoring. Do not close
		// it on the first undecided OID reading. Keep the histories separate.
		for _, s := range subs {
			if s.OID != 0 && a.eval.kept(cat)[subscriptionKey(s)] {
				a.eval.keep(cat, "subscription:"+s.Name)
			}
		}
		p.held[cat] = a.eval.kept(cat)
		p.verified[cat] = map[string]bool{}
	}
	for _, f := range findings {
		if keys := p.verified[f.Category]; keys != nil && !p.held[f.Category][f.ObjectIdentifier] {
			if _, present := p.names[f.ObjectIdentifier]; present {
				keys[f.ObjectIdentifier] = true
			}
		}
	}
}

// The statement leaves observation metadata and operator status untouched.
// On a gap it removes stale commands even if the last name did not change.
// A repeated gap with no new information does not rewrite the same rows.
func (p subscriptionEvidence) withdrawUnverified(ctx context.Context, a *Analyzer) error {
	if _, err := a.pool.Exec(ctx, withdrawSubscriptionSQL, p.names, p.verified, p.held); err != nil {
		return fmt.Errorf("withdraw unverified subscription advice: %w", err)
	}
	return nil
}

const subscriptionPendingSQL = `(f.status='suppressed' OR NOT ($3::jsonb ? f.category)
    OR COALESCE(($3::jsonb -> f.category) ? f.object_identifier, false))`

const withdrawSubscriptionSQL = `/* pg_sage analyzer */
    UPDATE sage.findings AS f
       SET title = COALESCE('Subscription ' || ($1::jsonb ->> f.object_identifier),
                            'Subscription') || ' (last observation)',
           detail = (COALESCE(f.detail,'{}'::jsonb) - 'manual_sql' - 'approval_required') ||
               jsonb_build_object('evidence_pending', ` + subscriptionPendingSQL + `,
                   'subscription', COALESCE($1::jsonb ->> f.object_identifier,
                                            f.detail->>'subscription')),
           recommended_sql = NULL, rollback_sql = NULL,
           recommendation = 'Check the latest complete reading before considering any change.'
     WHERE f.category IN ('subscription_errors','subscription_lag')
       AND f.status IN ('open','suppressed')
       AND (f.status='suppressed' OR
            NOT COALESCE(($2::jsonb -> f.category) ? f.object_identifier, false))
       AND (f.detail->'evidence_pending' IS DISTINCT FROM to_jsonb(` + subscriptionPendingSQL + `)
            OR f.detail ?| ARRAY['manual_sql','approval_required']
            OR f.recommended_sql IS NOT NULL OR f.rollback_sql IS NOT NULL
            OR ($1::jsonb ? f.object_identifier AND
                f.detail->>'subscription' IS DISTINCT FROM ($1::jsonb ->> f.object_identifier)))`
