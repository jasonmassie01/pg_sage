package changeplan

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/store"
)

// The final review preflight runs inside the executor's target lease. A
// worker that lost leadership or sees the emergency stop must refuse before
// it reads or writes anything.
func TestReviewPreflightRefusesLostAdmission(t *testing.T) {
	for _, tc := range []struct {
		name            string
		leader, stopped bool
	}{{"lost leadership", false, false}, {"emergency stop", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			// No pool: passing admission would panic in the transaction.
			e := &Engine{cfg: EngineConfig{Leader: func() bool { return tc.leader },
				Stopped: func(context.Context) bool { return tc.stopped }}}
			err := e.reviewPreflight(context.Background(), Plan{}, store.QueuedAction{}, 1)
			if err == nil || !strings.Contains(err.Error(), "lost admission") {
				t.Fatalf("review preflight without admission: %v", err)
			}
		})
	}
}
