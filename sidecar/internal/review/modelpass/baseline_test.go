package modelpass

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// A live answer shared one baseline between rising row counts and new temp writes.
// The source is the bounded hourly reader, with rows deliberately out of time order.
const sharedZero = "Workload composition shifted between the completed windows " +
	"as call volume fell while rows returned and temporary writes rose from zero, " +
	"with buffer reads remaining at zero."

const hourlySample = `{"profile":"review_telemetry_v1","view":"review_hourly",` +
	`"scope":"current database","source":"sage.query_rollup_hourly",` +
	`"excluded_rows":0,"reset_rows":0,"rows":[` +
	`{"hours_ago":1,"temp_writes":402,"rows_returned":410,"calls":10,"reads":0},` +
	`{"hours_ago":2,"temp_writes":0,"rows_returned":100,"calls":100,"reads":0}]}`

func TestReviewZeroBaselineBinding(t *testing.T) {
	const rise = "Temporary writes rose from zero."
	for _, tc := range []struct {
		name, text, before, after string
		ok                        bool
	}{
		{"correct", rise, "", "", true},
		{"lower bound", "temporary writes increased from zero", "402", "1", true},
		{"rows", "Rows returned rose from zero.", ":100,", ":0,", true},
		{"flat", "Buffer reads rose from zero.", "", "", false},
		{"different measure", "Rows returned rose from zero.", "", "", false},
		{"different direction", "Calls rose from zero.", "", "", false},
		{"shared baseline", sharedZero, "", "", false},
		{"baseline wording", "Rows returned rose from a baseline of zero.", "", "", false},
		{"unsupported cause", rise + " This proves a planner bug.", "", "", false},
		{"supported direction", "Rows increased and temporary writes appeared.", "", "", true},
		{"caution", "Do not infer non-use from zero local scans.", "", "", true},
		{"compound", "Buffer reads and calls increased from zero.", "", "", false},
		{"capitalization", "TEMPORARY WRITES rose FROM ZERO.", "", "", true},
		{"shared space", "Rows and calls increased from   zero.", "", "", false},
		{"gap", rise, "current database", "other database", false},
		{"unknown exclusion", rise, `"excluded_rows":0`, `"excluded_rows":null`, false},
		{"zero recent", rise, "402", "0", false},
		{"missing prior", rise, `"temp_writes":0`, `"temp_writes":-1`, false},
		{"ordinary catalog fact", "The point sample shows zero reads.", "", "", true},
		{"missing", "Temporary writes rose from zero.", "temp_writes", "irrelevant", false},
		{"null", rise, `"temp_writes":0`, `"temp_writes":null`, false},
		{"negative", rise, "402", "-1", false},
		{"same hour", rise, `"hours_ago":2`, `"hours_ago":1`, false},
		{"earlier comparison", rise, `"hours_ago":2`, `"hours_ago":3`, false},
		{"reset", rise, `"reset_rows":0`, `"reset_rows":1`, false},
		{"incomplete", rise, `"excluded_rows":0`, `"excluded_rows":1`, false},
		{"wrong profile", rise, "review_telemetry_v1", "other", false},
		{"wrong view", rise, "review_hourly", "review_coverage", false},
		{"malformed", rise, "{", "[", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := agentloop.Evidence{ID: "review/5/1/history_1",
				Text: strings.ReplaceAll(hourlySample, tc.before, tc.after)}
			c := checker{}
			if err := c.ground(tc.text, []agentloop.Evidence{e}); (err == nil) != tc.ok {
				t.Errorf("expected grounded=%v, got %v", tc.ok, err)
			}
		})
	}
}

func TestReviewZeroBaselineRequiresOneConsistentSource(t *testing.T) {
	const rise = "Temporary writes rose from zero."
	e := agentloop.Evidence{ID: "review/5/1/history_1", Text: hourlySample}
	wrong := agentloop.Evidence{ID: "review/5/1/probe_1", Text: hourlySample}
	bad := agentloop.Evidence{ID: "review/5/1/history_2",
		Text: strings.Replace(hourlySample, `"temp_writes":0`, `"temp_writes":1`, 1)}
	c := checker{evidence: map[string]agentloop.Evidence{"E1": e, "E2": bad}}
	for _, set := range [][]agentloop.Evidence{nil, {wrong}, {e, bad}, {bad, e}} {
		if err := c.ground(rise, set); err == nil {
			t.Fatal("unverified or conflicting baseline allowed")
		}
	}
	got := c.hypotheses([]hypothesis{{
		Title: "Investigate workload shift", Target: "recent workload", Kind: "query",
		Claims: []agentloop.Claim{claim(rise, "E1"), claim(sharedZero, "E1")}, Rationale: sharedZero,
	}})
	if len(got) != 1 || len(got[0].Claims) != 1 || got[0].Claims[0].Text != rise ||
		got[0].Rationale != "" || len(c.dropped) != 2 || c.dropped[0].Reason != agentloop.DropUngrounded {
		t.Fatalf("lost the valid follow-up or accepted mixed observations: %+v", got)
	}
}
