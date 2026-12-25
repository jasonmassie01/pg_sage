package bridge_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
)

func TestLinkedActionIncludesOnlyConfirmedRecoveryTime(t *testing.T) {
	f := review(t)
	link := f.propose(t)
	if link.ActionOutcome != "" || link.RolledBackAt != nil || link.ExecutedAt != nil {
		t.Fatalf("action on unsigned proposal %+v", link)
	}
	ctx := t.Context()
	f.approve(t, link)
	now := time.Now()
	engine := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
	if err := engine.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	f.assertAppliedOnce(t, link.PlanID)
	initial, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id)
	if err != nil || initial == nil || initial.ExecutedAt == nil || initial.ActionID == nil ||
		initial.RolledBackAt != nil || initial.ActionOutcome == "" {
		t.Fatalf("lost action time %+v %v", initial, err)
	}
	when := initial.ExecutedAt.Add(time.Hour)
	for _, state := range []string{"success", "rolling_back", "rollback_failed", "rolled_back"} {
		tag, err := f.Pool.Exec(ctx, `UPDATE sage.action_log
			SET outcome=$1, measured_at=$2 WHERE id=$3`, state, when, *initial.ActionID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("fixture %s %v %v", state, tag, err)
		}
		got, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id)
		if err != nil || got.ActionOutcome != state || !got.ExecutedAt.Equal(*initial.ExecutedAt) ||
			(got.RolledBackAt != nil) != (state == "rolled_back") ||
			got.RolledBackAt != nil && !got.RolledBackAt.Equal(when) {
			t.Fatalf("recovery receipt %s %+v %v", state, got, err)
		}
	}
}

// A persisted investigation can still be read for audit after authority or
// partition changes. It can no longer request measurements in a new scope.
func TestReviewHistoryBindingCanNeverFollowAReplacedMember(t *testing.T) {
	f := review(t)
	for _, tc := range []struct {
		edit string
		want int
	}{
		{"", 0},
		{"UPDATE sage.review_investigation SET history_id=777", -2},
		{"UPDATE sage.review_investigation SET history_id=NULL", -2},
		{"UPDATE sage.review_investigation SET history_id=0,actor='other'", -2},
	} {
		if tc.edit != "" {
			f.exec(t, tc.edit)
		}
		got, err := coordinator.ByID(t.Context(), f.Pool, f.Database, f.id)
		if err != nil || got == nil || got.RunID != f.id || got.HistoryID != tc.want {
			t.Fatalf("scope after %q: %+v %v", tc.edit, got, err)
		}
		data, err := json.Marshal(got)
		if err != nil || bytes.Contains(data, []byte("history_id")) ||
			bytes.Contains(data, []byte("HistoryID")) {
			t.Fatalf("internal binding exposed %v", err)
		}
	}
}
