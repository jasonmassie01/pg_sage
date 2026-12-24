package executor

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/tuner"
)

func TestRetirementNeverReappliesAutomatically(t *testing.T) {
	sql := tuner.BuildInsertSQL(42, "SeqScan(o)")
	if got, err := scopeHintRollback(t.Context(), nil, 8, sql); got != "" ||
		!errors.Is(err, errHintRestoreReview) {
		t.Fatalf("unreviewed restore %s %v", got, err)
	}
}

func TestRetirementBindsTheExactHintAndTheUndo(t *testing.T) {
	const id int64 = -9223372036854775807
	r := tuner.Retirement{QueryID: id, Hint: "SeqScan(o)", Status: "retired",
		Record: 14, Revision: "500", Installed: "444:(0,1)"}
	sql := tuner.BuildDeleteSQL(id, r.Hint)
	undo := tuner.BuildInsertSQL(id, r.Hint)
	detail := map[string]any{"retire_guard": r}
	before := map[string]any{}
	if err := captureRetirement(sql, undo, detail, before); err != nil || before["retire_guard"] != r {
		t.Fatalf("lost evidence %+v %v", before, err)
	}
	for _, tc := range []struct {
		forward, reverse string
		detail           map[string]any
	}{
		{sql, "", detail}, {sql, tuner.BuildInsertSQL(id, "SeqScan(t)"), detail},
		{tuner.BuildDeleteSQL(1, r.Hint), undo, detail}, {sql, undo, nil},
		{sql, undo, map[string]any{"retire_guard": 3}},
	} {
		if err := captureRetirement(tc.forward, tc.reverse, tc.detail, map[string]any{}); err == nil {
			t.Fatalf("mismatched retirement allowed %+v", tc)
		}
	}
}
