package briefing

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/outcomes"
)

// The activity feed reads outstanding harm independently of the history cap.
// Reuse the in-window evidence, without re-reporting older standing issues.
func TestDigestDecisionCappedHistoryKeepsRecovery(t *testing.T) {
	p := digestDB(t)
	w := digestWorker(p, nil, true, 0)
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	earlier := start.Add(-time.Hour)
	old := digestAction(t, p, earlier, "rollback_failed", 35)
	recent := digestAction(t, p, earlier, "rollback_failed", 35)
	for i, id := range []int64{old, recent} {
		at := start.Add(time.Duration(i-1) * 10 * time.Minute)
		digestJudgment(t, p, id, at.Add(-time.Minute), "regressed")
		mustExec(t, p, `UPDATE sage.action_log SET measured_at=$1 WHERE id=$2`,
			at.Add(time.Duration(i)*time.Minute), id)
	}
	mustExec(t, p, `INSERT INTO sage.action_log (executed_at,action_type,outcome,sql_executed)
		SELECT $1,'analyze','success','ANALYZE t' FROM generate_series(1, $2::int)`,
		start.Add(5*time.Minute), outcomes.MaxLimit)
	visible := digestAction(t, p, start.Add(6*time.Minute), "rollback_failed", 20)
	digestJudgment(t, p, visible, start.Add(7*time.Minute), "regressed")
	mustExec(t, p, `UPDATE sage.action_log SET measured_at=$1 WHERE id=$2`,
		start.Add(8*time.Minute), visible)
	d := w.buildDigest(t.Context(), Window{Start: start, End: start.Add(15 * time.Minute)}, false)
	body := d.Text()
	if !d.Counts.Incomplete || d.Counts.Regressed != 2 || d.Counts.Earlier != 1 ||
		d.Counts.RecoveryReview != 2 || d.Counts.SavedHours != 0 {
		t.Errorf("expected two affected actions, one old execution, got %+v", d.Counts)
	}
	for id, want := range map[int64]int{old: 0, recent: 1, visible: 1} {
		if got := strings.Count(body, fmt.Sprintf("#%d ", id)); got != want {
			t.Errorf("action %d appears %d times, want %d: %s", id, got, want, body)
		}
	}
}
