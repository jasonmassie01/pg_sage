package changeplan

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// A measured improvement cannot displace a general safety veto or erase a
// failed action state, even if the other side of the ledger looks healthy.
func TestPilotWatchVeto(t *testing.T) {
	f := newEngineFixture(t, "watch_veto")
	p := f.approved(chain(1, 101))
	f.tick()
	s := f.get(p.ID).Steps[0]
	if s.Runtime.ActionLogID == nil || s.Runtime.ExecutedAt == nil {
		t.Fatalf("missing step action: %+v", s.Runtime)
	}
	a := *s.Runtime.ActionLogID
	cut := *s.Runtime.ExecutedAt
	seedCounterWindows(t, f.pool, cut)
	s.Guardrails = nil // The blocks-only comparison improves in this fixture.
	for _, tc := range []struct{ lifecycle, generic, want string }{
		{"success", "neutral", "improved"},
		{"success", "regressed", "regressed"},
		{"success", "insufficient_evidence", "insufficient_evidence"},
		{"success", "unverifiable", "unverifiable"},
		{"failed", "neutral", "unverifiable"},
		{"rollback_failed", "improved", "unverifiable"},
		{"rollback_withheld", "improved", "unverifiable"},
	} {
		_, err := f.pool.Exec(f.ctx, "UPDATE sage.action_log SET outcome=$1 WHERE id=$2",
			tc.lifecycle, a)
		if err != nil {
			t.Fatal(err)
		}
		out := verify.Outcome{ActionLogID: a, Verdict: tc.generic, Reason: "conflicting ledger test"}
		if err := verify.NewOutcomeStore(f.pool).RecordVerdict(f.ctx, out); err != nil {
			t.Fatal(err)
		}
		v, err := NewDBVerdicts(f.pool).VerdictForStep(f.ctx, s, cut.Add(35*time.Minute))
		if err != nil || v.Verdict != tc.want || v.ActionOutcome != tc.lifecycle {
			t.Errorf("%+v: verdict %+v, err %v", tc, v, err)
		}
	}
}
