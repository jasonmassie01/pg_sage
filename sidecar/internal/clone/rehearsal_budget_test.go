package clone

import (
	"errors"
	"testing"
	"time"
)

type sharedLab struct{ *fakeInner }

func (sharedLab) TargetKey() string { return "one shared database" }

func TestRehearsalBudgetNeedsReceiptAndAnExclusiveTarget(t *testing.T) {
	store, pool, ctx := receiptStore(t)
	cfg := rehearsalConfig()
	cfg.AllowFullCopy = true
	inner := &fakeInner{pool: pool}
	thin := newReceipting(t, inner, store)
	estimate, err := thin.RehearsalBudget(ctx, time.Minute)
	if err != nil || estimate.Kind != KindThinClone || estimate.InstanceHours != 0 {
		t.Fatalf("thin estimate %+v err %v", estimate, err)
	}
	// Deliberately erase Describer to exercise the full-copy fallback.
	opaque := struct{ Provider }{inner}
	p, err := NewReceiptingProvider(opaque, store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []time.Duration{0, cfg.TTL, cfg.TTL + time.Second} {
		if _, err := p.RehearsalBudget(ctx, limit); !errors.Is(err, ErrInvalidReceipt) {
			t.Fatalf("budget %s outside receipt lifetime accepted: %v", limit, err)
		}
	}
	cost, err := p.RehearsalBudget(ctx, time.Minute)
	if err != nil || cost.Kind != KindFullCopy || cost.Priced || cost.InstanceHours != 1.25 {
		t.Fatalf("estimate %+v err %v", cost, err)
	}
	c, err := p.Create(ctx, CloneSpec{IncludeData: true})
	if err != nil {
		t.Fatal(err)
	}
	r, err := p.ActiveRehearsal(ctx, c.ID)
	if err != nil || r.ID <= 0 || r.Estimate == nil || *r.Estimate != cost {
		t.Fatalf("active receipt %+v err %v", r, err)
	}
	if err := p.Destroy(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ActiveRehearsal(ctx, c.ID); !errors.Is(err, ErrReceiptNotFound) {
		t.Fatalf("closed receipt still active: %v", err)
	}
	shared, err := NewReceiptingProvider(sharedLab{&fakeInner{}}, store, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shared.RehearsalBudget(ctx, time.Minute); !errors.Is(err, ErrCloneKindRefused) {
		t.Fatalf("shared target accepted: %v", err)
	}
}
