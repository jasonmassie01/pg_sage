package bridge_test

import (
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
	"github.com/pg-sage/sidecar/internal/verify"
)

// Each read constructs a fresh source, like a collector restart. The entire
// pin decision is read-only. The actual background monitor remains active.
func (f *fixture) checkPins(t *testing.T, active bool) {
	t.Helper()
	got, err := verify.NewPostgresStateStore(f.Pool, 1).OpenTargetIDs(t.Context())
	var want []int64
	if active {
		want = []int64{-9223372036854775807}
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("collector pins %v, %v, want %v", got, err, want)
	}
}

func TestPilotPinLifecycle(t *testing.T) {
	f := scoped(t, "orders")
	l := f.propose(t)
	f.checkPins(t, false)
	f.approve(t, l)
	f.checkPins(t, false)
	now := time.Now()
	e := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
	for range 2 {
		if err := e.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.checkPins(t, true)
	}
	f.assertPinVetoes(t)
	// Admission expiry concerns future execution. A committed change still
	// needs samples through its approved observation deadline.
	f.exec(t, "UPDATE sage.review_proposal SET expires_at=now()-interval '1 minute'")
	f.exec(t, "UPDATE sage.action_log SET outcome='success'")
	f.exec(t, "UPDATE sage.action_outcome SET verdict='neutral'")
	f.checkPins(t, true)
	f.exec(t, "UPDATE sage.plan_step SET state='kept'")
	f.checkPins(t, false)
}

func (f *fixture) assertPinVetoes(t *testing.T) {
	t.Helper()
	for _, tc := range []struct{ veto, restore string }{
		{"UPDATE sage.plan SET status='cancelled'", "UPDATE sage.plan SET status='running'"},
		{"UPDATE sage.plan SET status='halted'", "UPDATE sage.plan SET status='running'"},
		{"UPDATE sage.plan SET pause_reason='stop'", "UPDATE sage.plan SET pause_reason=''"},
		{"UPDATE sage.plan_step SET state='reverted'", "UPDATE sage.plan_step SET state='judging'"},
		{"UPDATE sage.plan_step SET executed_at=now()-interval '61 minutes'",
			"UPDATE sage.plan_step SET executed_at=now()"},
		{"UPDATE sage.plan_approval SET voided_at=now(),void_reason='cancelled'",
			"UPDATE sage.plan_approval SET voided_at=NULL,void_reason=NULL"},
		{"UPDATE sage.plan_approval SET plan_hash=repeat('0',64)",
			"UPDATE sage.plan_approval SET plan_hash=(SELECT plan_hash FROM sage.plan)"},
		{"UPDATE sage.plan_step SET target_queryids=ARRAY[1::bigint]",
			"UPDATE sage.plan_step SET target_queryids=ARRAY[-9223372036854775807::bigint]"},
		{"UPDATE sage.action_log SET outcome='rolled_back'",
			"UPDATE sage.action_log SET outcome='monitoring'"},
		{"UPDATE sage.action_outcome SET verdict='regressed'",
			"UPDATE sage.action_outcome SET verdict='pending'"},
		{"UPDATE sage.action_queue SET status='failed'",
			"UPDATE sage.action_queue SET status='executed'"},
		{"UPDATE sage.review_proposal SET database_oid=0",
			`UPDATE sage.review_proposal SET database_oid=
             (SELECT oid FROM pg_database WHERE datname=current_database())`},
	} {
		t.Run(tc.veto, func(t *testing.T) {
			f.exec(t, tc.veto)
			defer f.exec(t, tc.restore)
			f.checkPins(t, false)
		})
		f.checkPins(t, true)
	}
}
