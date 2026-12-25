package clone

import (
	"context"
	"time"
)

// RehearsalBudget requires a per-run data clone, with a durable receipt
// that outlives the work. Estimate uses the same TTL and rate as Create.
func (p *ReceiptingProvider) RehearsalBudget(ctx context.Context,
	limit time.Duration) (Cost, error) {
	if p == nil || p.store == nil || p.store.pool == nil {
		return Cost{}, ErrNoReceiptStore
	}
	if p.cfg.Purpose != PurposeRehearsal || limit <= 0 || limit >= p.cfg.TTL {
		return Cost{}, ErrInvalidReceipt
	}
	if _, shared := p.inner.(SharedTarget); shared {
		return Cost{}, ErrCloneKindRefused
	}
	capability, err := CheckOptIn(ctx, p.inner, p.cfg.AllowFullCopy)
	if err != nil {
		return Cost{}, err
	}
	if capability.MaxTTL > 0 && capability.MaxTTL <= limit {
		return Cost{}, ErrInvalidReceipt
	}
	return capability.Estimate(p.cfg.TTL, p.cfg.Rate), nil
}

// ActiveRehearsal binds a live resource to this holder's unexpired receipt.
// A matching reference alone is insufficient across providers and scopes.
func (p *ReceiptingProvider) ActiveRehearsal(ctx context.Context, ref string) (Receipt, error) {
	id, ok := p.ReceiptOf(ref)
	if !ok {
		return Receipt{}, ErrReceiptNotFound
	}
	r, ok, err := p.store.ActiveRef(ctx, ref)
	if err != nil {
		return Receipt{}, err
	}
	if !ok || r.ID != id || r.Adapter != p.cfg.Adapter || r.Scope != p.cfg.Scope ||
		r.HolderID != p.cfg.Holder || r.Purpose != PurposeRehearsal || r.Estimate == nil {
		return Receipt{}, ErrReceiptState
	}
	return r, nil
}
