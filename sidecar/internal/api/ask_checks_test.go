package api

import (
	"github.com/pg-sage/sidecar/internal/ask"
	"github.com/pg-sage/sidecar/internal/fleet"
	"strings"
	"testing"
)

// No store or shared mutable state is needed for a disconnected answer.
func TestChecksWithoutTarget(t *testing.T) {
	for _, q := range ask.Questions("shop") {
		got := AskChecks(nil, nil, nil, "shop")(t.Context(), q.ID)
		if got == "" || strings.Contains(strings.ToLower(got), "fine") ||
			!strings.Contains(got, "shop") {
			t.Errorf("offline %s returned %q", q.ID, got)
		}
	}
	if got := AskChecks(fleet.NewManager(nil), nil, nil, "shop")(t.Context(), "ok"); !strings.Contains(got, "shop") {
		t.Fatalf("unregistered %q", got)
	}
}
