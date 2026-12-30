package executor

import (
	"strings"
	"testing"
)

// The Changes resource reads only the redacted fields of the durable queue.
// Verify both the failure signal and the operator's next step after the run.
func TestMigrationValidationFailureProgress(t *testing.T) {
	for _, tc := range []struct {
		code string
		next string
	}{
		{"validation_nulls", "data owner"},
		{"validation_busy", "quiet"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			f := newPendingValidation(t)
			if f.digest == "" {
				return
			}
			a := f.approve(t, f.propose(t))
			if tc.code == "validation_busy" {
				tx, err := f.e.pool.Begin(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(f.ctx) }()
				const lock = "LOCK TABLE public.g7_orders IN SHARE UPDATE EXCLUSIVE MODE"
				if _, err := tx.Exec(f.ctx, lock); err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.e.RunApprovedAction(f.ctx, a, 8)
			c, read := f.q.Change(f.ctx, a.ID)
			if err == nil || read != nil || c.Status != "failed" || c.Verification != "failed" ||
				c.Code != tc.code || !strings.Contains(c.Detail, tc.next) ||
				strings.Contains(c.Detail, "g7_orders") || c.ActionID == nil || *c.ActionID <= 0 {
				t.Fatalf("result=%+v error=%v read=%v", c, err, read)
			}
			f.assertRows(t, false, true)
		})
	}
}
