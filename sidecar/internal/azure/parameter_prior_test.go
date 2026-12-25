package azure

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
)

// The adapter rereads the parameter immediately before its PUT. A change
// in source alone matters even when the active value happens to match.
func TestParameterPriorPinsProviderSourceAndValue(t *testing.T) {
	ctx := t.Context()
	arm := newFakeARM()
	p := arm.params["work_mem"]
	p.Source = "system-default"
	a := testAdapter(t, arm)
	c := change("work_mem", "8MB")
	prior, err := a.ReadParameter(ctx, c)
	if err != nil || prior.Source != "system-default" || prior.Value != "4096" ||
		prior.Default != "4096" || prior.Unit != "KB" || !prior.Dynamic {
		t.Fatalf("typed parameter prior = %+v, %v", prior, err)
	}
	c.Prior = &prior
	arm.mu.Lock()
	p.Source = "user-override"
	arm.mu.Unlock()
	if _, err := a.ApplyParameter(ctx, c); !errors.Is(err, executor.ErrManagedParameterChanged) {
		t.Fatalf("same value but different source returned %v", err)
	}
	if len(arm.putBodies) != 0 || p.Value != "4096" {
		t.Fatal("stale provider request was sent")
	}
	fresh, err := a.ReadParameter(ctx, c)
	if err != nil || fresh.Source != "user-override" {
		t.Fatalf("fresh source = %+v, %v", fresh, err)
	}
	c.Prior = &fresh
	got, err := a.ApplyParameter(ctx, c)
	if err != nil || !got.InEffect || len(arm.putBodies) != 1 || p.Value != "8192" {
		t.Fatalf("fresh request = %+v, value=%s, %v", got, p.Value, err)
	}
}
