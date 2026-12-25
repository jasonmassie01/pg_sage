package forecaster

import (
	"context"
	"github.com/pg-sage/sidecar/internal/runway"
	"testing"
)

// ResolveCapacity only reads the supplied snapshot.
func TestReportedCapacityIsNotCloudTelemetry(t *testing.T) {
	reported := func(context.Context) (float64, string, bool) { return 4096, runway.CapacityDeclared, true }
	for _, tc := range []struct {
		file     int64
		expected float64
	}{{0, 4096}, {8192, 8192}} {
		got := ResolveCapacity(t.Context(), tc.file, reported)
		if got.Managed || got.Source != CapacityDeclared || got.Bytes != tc.expected {
			t.Errorf("reported capacity, file %d: %+v", tc.file, got)
		}
	}
	missing := func(context.Context) (float64, string, bool) { return 0, runway.CapacityDeclared, false }
	if got := ResolveCapacity(t.Context(), 0, missing); got.Managed || got.Source != CapacityUndeclared {
		t.Errorf("missing answer %+v", got)
	}
}
