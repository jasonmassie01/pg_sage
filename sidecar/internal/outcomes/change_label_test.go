package outcomes

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/change"
)

// The same statement can move through several results between two reads.
// Every receipt must describe exactly the row read in that snapshot.
func TestOutcomeHistoryMatchesCurrentChange(t *testing.T) {
	p := outcomesDB(t, "history_change_label")
	id := action(t, p, testNow.Add(-time.Minute), "create_index", "success", "DROP INDEX i")
	for _, want := range []struct{ outcome, decided string }{
		{"success", ""}, {"success", "pending"}, {"success", "improved"},
		{"rolled_back", "improved"},
	} {
		if want.decided != "" {
			verdict(t, p, id, want.decided,
				`{"metric":"blocks_per_call","change_pct":-25}`, "measured")
		}
		if want.outcome == "rolled_back" {
			exec(t, p, "UPDATE sage.action_log SET outcome='rolled_back' WHERE id=$1", id)
		}
		got := read(t, p, Query{})
		if len(got.Rows) != 1 || got.Rows[0].ActionID != id {
			t.Fatalf("wrong row: %+v", got)
		}
		raw, err := json.Marshal(got.Rows[0])
		if err != nil {
			t.Fatal(err)
		}
		var view change.Info
		expected := change.FromAction(want.outcome, want.decided)
		if err := json.Unmarshal(raw, &view); err != nil || view.Run != expected.Run ||
			view.Result != expected.Result || view.Label != expected.Label || view.Text != expected.Text {
			t.Fatalf("%s: got %+v, want %+v (%v)", raw, view, expected, err)
		}
	}
}
