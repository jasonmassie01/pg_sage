package changeplan

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
)

// A run whose outcome is unknown (the change may have committed while its
// record did not) halts the step as interrupted_unknown. It is never a
// failed step: Resume would then skip it and continue on an unknown state.
func TestEngine_LostAcknowledgementHaltsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, label, reason string
		set                 func(*fakeExec)
	}{
		{"executed but unrecorded", "lost_ack_unrecorded", "ledger insert failed",
			func(x *fakeExec) {
				x.runErr = fmt.Errorf("record action: %w: ledger insert failed",
					executor.ErrExecutedButUnrecorded)
			}},
		{"indeterminate", "lost_ack_indeterminate", "connection lost after COMMIT",
			func(x *fakeExec) {
				x.runErr = fmt.Errorf("%w: connection lost after COMMIT", executor.ErrIndeterminate)
			}},
		{"no action log", "lost_ack_zero_id", "no action log ID",
			func(x *fakeExec) { x.runLost = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEngineFixture(t, tc.label)
			tc.set(f.exec)
			p := f.approved(chain(2, 101))
			f.tick()
			checkHaltedUnknown(t, f, p, tc.reason)
			if err := f.store.Resume(f.ctx, p.ID, p.PlanHash, 7); !errors.Is(err, ErrNotResumable) {
				t.Fatalf("an unknown outcome resumed: %v", err)
			}
			f.exec.runErr, f.exec.runLost = nil, false
			f.tick()
			f.tick()
			checkHaltedUnknown(t, f, p, tc.reason)
			if got := f.get(p.ID).Steps[1].Runtime.State; got != StatePending ||
				f.manual.callCount() != 0 {
				t.Fatalf("the plan moved on: step 2 %s, %d runs", got, f.manual.callCount())
			}
		})
	}
}

func checkHaltedUnknown(t *testing.T, f *engineFixture, p Plan, reason string) {
	t.Helper()
	got := f.get(p.ID)
	rt := got.Steps[0].Runtime
	if got.Status != StatusHalted || rt.State != StateHalted ||
		!strings.HasPrefix(rt.StateReason, ReasonInterruptedUnknown) ||
		!strings.Contains(rt.StateReason, reason) || strings.Contains(rt.StateReason, "<nil>") ||
		rt.QueueID == nil {
		t.Fatalf("plan %s, step 1 %+v: want halted %s (%s)", got.Status, rt,
			ReasonInterruptedUnknown, reason)
	}
	var status string
	err := f.pool.QueryRow(f.ctx, `SELECT status FROM sage.action_queue WHERE id=$1`,
		*rt.QueueID).Scan(&status)
	if err != nil || status == "failed" {
		t.Fatalf("queue item %d is %q (%v): an unknown outcome is not a failure",
			*rt.QueueID, status, err)
	}
}
