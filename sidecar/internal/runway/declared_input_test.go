package runway

import (
	"context"
	"math"
	"testing"
)

// No shared state; live updates are exercised through backup.Store.
func TestOperatorCapacityDoesNotImplyTelemetry(t *testing.T) {
	src := func(context.Context) (float64, string, bool) { return 4096, CapacityDeclared, true }
	opts := Options{Capacity: src}
	if got := capacity(t.Context(), opts); got.Source != CapacityDeclared || got.Bytes != 4096 {
		t.Errorf("manual answer %+v", got)
	}
	opts.DiskCapacityBytes = 8192
	if got := capacity(t.Context(), opts); got.Source != CapacityDeclared || got.Bytes != 8192 {
		t.Errorf("explicit override %+v", got)
	}
	opts.Capacity = func(context.Context) (float64, string, bool) { return math.Inf(1), CapacityDeclared, true }
	opts.DiskCapacityBytes = 0
	if got := capacity(t.Context(), opts); !math.IsNaN(got.Bytes) {
		t.Errorf("invalid %+v", got)
	}
}
