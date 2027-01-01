package analyzer

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The collector can fail before producing even a partial snapshot. Do
// not count a cycle, publish a new finding, or hide the original error.
func (a *Analyzer) holdSubscriptionCycle(ctx context.Context, cause error) error {
	a.anomalies.interruptWaitRuns()
	a.holdCachedSubscriptions()
	if err := a.relaySubscriptions(ctx, nil); err != nil {
		cause = errors.Join(cause, err)
	}
	if a.pool == nil || a.eval == nil {
		return cause
	}
	p := newSubscriptionEvidence()
	if latest := a.eval.subscriptions; latest != nil {
		// A stale collector cannot withdraw another writer's newer evidence.
		latest.remaining = a.subscriptionLimit()
		err := latest.transaction(ctx, a.pool, func(ctx context.Context, tx pgx.Tx) error {
			return p.withdrawUnverified(ctx, tx)
		})
		return errors.Join(cause, err)
	}
	ctx, cancel := context.WithTimeout(ctx, a.subscriptionLimit())
	defer cancel()
	return errors.Join(cause, p.withdrawUnverified(ctx, a.pool))
}

// Previously returned readings may share their detail maps. Replace the
// cached detail with a private copy instead of mutating a reader's data.
func (a *Analyzer) holdCachedSubscriptions() {
	if a.eval != nil && a.eval.subscriptions != nil {
		clear(a.eval.subscriptions.deferred)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.findings {
		pendingSubscription(&a.findings[i])
	}
}

// The inventory, the open findings and the undecided identities are three
// different sets. Only an emitted, verified finding can retain action text.
// A known inventory may be empty. An absent one proves nothing.
type subscriptionEvidence struct {
	names    map[string]string
	observed map[string]map[string]bool
	verified map[string]map[string]bool
	held     map[string]map[string]bool
}

func newSubscriptionEvidence() subscriptionEvidence {
	return subscriptionEvidence{
		names:    map[string]string{},
		observed: map[string]map[string]bool{},
		verified: map[string]map[string]bool{},
		held:     map[string]map[string]bool{},
	}
}

func (a *Analyzer) reconcileSubscriptions(ctx context.Context, published []Finding,
	evaluated map[string]bool, publishable bool) error {
	if a.pool == nil || (!a.eval.touched("subscription_errors") &&
		!a.eval.touched("subscription_lag")) {
		return nil
	}
	p := newSubscriptionEvidence()
	cur := a.lastAnalyzed
	if publishable && cur != nil && cur.CollectedAt.Equal(a.eval.evidenceAt()) &&
		hasSubscriptions(cur, nil) {
		p.observe(a, evaluated, published)
	}
	if a.eval.subscriptions != nil {
		return a.closeSubscriptions(ctx, p, evaluated)
	}
	ctx, cancel := context.WithTimeout(ctx, a.subscriptionLimit())
	defer cancel()
	err := p.withdrawUnverified(ctx, a.pool)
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
	for _, s := range subs {
		p.names[subscriptionKey(s)] = s.Name
	}
	for _, cat := range []string{"subscription_errors", "subscription_lag"} {
		if !evaluated[cat] {
			continue
		}
		ids := make([]string, 0, len(subs))
		for _, s := range subs {
			// A pause ends lag monitoring without proving recovery.
			if cat == "subscription_lag" && !s.Enabled {
				continue
			}
			key := subscriptionKey(s)
			ids = append(ids, key)
			// Keep a legacy alert open on an undecided first OID reading.
			if s.OID != 0 && a.eval.kept(cat)[key] {
				a.eval.keep(cat, "subscription:"+s.Name)
			}
		}
		a.eval.observeIdentities(cat, ids...)
		p.observed[cat] = a.eval.observedIdentities(cat)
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
func (p subscriptionEvidence) withdrawUnverified(ctx context.Context, db findingDB) error {
	if _, err := db.Exec(ctx, withdrawSubscriptionSQL, p.names, p.verified, p.held); err != nil {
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
