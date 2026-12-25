package rollout

import (
	"errors"
	"testing"
)

func TestQuietCanaryDoesNotUndoMeasuredChanges(t *testing.T) {
	for _, v := range []string{"unverifiable", "insufficient_evidence", "expired"} {
		b := newRollbackBackend()
		b.outcomes["b"] = reviewVerdict("12", "success", v)
		req := healthyRolloutRequest("a", "b", "c")
		req.Policy.KeepUnmeasured = true
		got, err := NewEngine(b, b).Rollout(t.Context(), req)
		if err != nil || !got.Halted || got.HaltReason != HaltVerificationPending ||
			len(b.rolledBack) > 0 || b.applyCalls["c"] != 0 ||
			got.Instances["b"].Status != StatusVerificationPending {
			t.Fatalf("quiet %s: %+v %v", v, got, err)
		}
	}
}

func TestReviewRolloutStopsAtLocalErrorAndUndoesRegression(t *testing.T) {
	b := newRollbackBackend()
	req := healthyRolloutRequest("a", "b", "c")
	req.Policy.KeepUnmeasured = true
	b.reverifyErrors["b"] = errors.New("outside the allowed window")
	got, err := NewEngine(b, b).Rollout(t.Context(), req)
	if err == nil || !got.Halted || len(b.rolledBack) != 0 || b.applyCalls["c"] != 0 {
		t.Fatalf("local error %+v %v", got, err)
	}
	b = newRollbackBackend()
	b.outcomes["b"] = reviewVerdict("12", "success", "regressed")
	got, err = NewEngine(b, b).Rollout(t.Context(), req)
	if err != nil || !got.Halted || got.RolledBack != 2 || b.applyCalls["c"] != 0 {
		t.Fatalf("regression %+v %v", got, err)
	}
}
