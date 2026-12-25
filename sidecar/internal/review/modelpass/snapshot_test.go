package modelpass

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// These are synthetic copies of the bounded readers' JSON, not database mocks.
// Test the same receipt interpretation at claim, report and ranking boundaries.
const (
	catalogHead = `{"observed_at":"2026-12-15T21:06:04.709016759Z",` +
		`"profile":"review_catalog_v1","scope":"current database","topic":`
	vacuumSample = catalogHead + `"vacuum","values":{"tables":2,"active_workers":0,` +
		`"vacuumed_tables":0,"estimated_dead_rows":0}}`
	indexSample = catalogHead + `"index_usage","values":{"indexes":3,"stats_reset":null,` +
		`"replica_usage":"unknown","cumulative_scans":0,"zero_local_scans":3}}`
	lockSample = catalogHead + `"locks","values":{"sessions":5,"waiting_for_lock":1,` +
		`"oldest_xact_seconds":null}}`
	coverageSample = `{"scope":"current database","profile":"review_telemetry_v1",` +
		`"view":"review_coverage","source":"sage.query_rollup_coverage",` +
		`"start":"2026-12-14T21:00:00+00:00","end":"2026-12-15T21:00:00+00:00",` +
		`"observed_hours":0,"requested_hours":24,"excluded_rows":0,"reset_rows":0,` +
		`"rows":[],"missing_hours_ago":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21,22,23,24]}`
	zeroCoverage = "review_coverage has 0 observed hours across the 24-hour window, " +
		"leaving database-wide execution coverage and epoch breaks unverified."
	vacuumClaim = "Catalog vacuum telemetry shows 2 tables, 0 active autovacuum workers, " +
		"0 vacuumed_tables, and 0 estimated_dead_rows."
	indexClaim = "All 3 cataloged indexes report 0 cumulative local scans, " +
		"but stats_reset is null and replica_usage is unknown."
	lockClaim = "The locks signal reports 5 sessions, 1 waiting_for_lock, " +
		"and oldest_xact_seconds=null at 2026-12-15T21:06:04.709016759Z."
)

func snapshotChecker() *checker {
	c := &checker{evidence: map[string]agentloop.Evidence{
		"E1": {ID: "review/3/1/probe_1", Text: vacuumSample},
		"E2": {ID: "review/3/1/probe_2", Text: indexSample},
		"E3": {ID: "review/3/1/probe_3", Text: lockSample},
		"E4": {ID: "review/3/1/history_2", Text: coverageSample},
	}}
	for alias, e := range c.evidence {
		e.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(e.Text)))
		c.evidence[alias] = e
	}
	return c
}

func TestReviewTypedSnapshots(t *testing.T) {
	for _, tc := range []struct{ alias, text string }{
		{"E1", vacuumClaim},
		{"E1", "The vacuum signal reports 2 tables, 0 estimated_dead_rows, " +
			"0 active_workers, and 0 vacuumed_tables at observation time."},
		{"E2", indexClaim},
		{"E2", "All 3 indexes report zero local scans (cumulative_scans=0, " +
			"zero_local_scans=3) with stats_reset=null and replica_usage=unknown."},
		{"E3", lockClaim},
		{"E4", zeroCoverage},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			c := snapshotChecker()
			claims := []agentloop.Claim{claim(tc.text, tc.alias)}
			got := c.reports([]reportItem{{Dimension: "risk", Claims: claims, Text: tc.text}})
			if len(got) != 1 || len(got[0].Claims) != 1 || got[0].Text != tc.text ||
				got[0].Claims[0].Text != tc.text || got[0].Claims[0].Aliases[0] != tc.alias ||
				c.kept != 1 || len(c.dropped) != 0 || len(c.rejected) != 0 {
				t.Fatalf("lost supported snapshot: got %+v, dropped %+v", got, c.dropped)
			}
		})
	}
}

func TestReviewSnapshotBoundaries(t *testing.T) {
	for _, tc := range []struct{ alias, text, before, after string }{
		{"E1", vacuumClaim, "review_catalog_v1", "review_catalog_v2"},
		{"E1", vacuumClaim, "current database", "another database"},
		{"E1", vacuumClaim, "vacuum\"", "locks\""},
		{"E1", vacuumClaim, "2026-12-15", "invalid"},
		{"E1", vacuumClaim, `"active_workers":0`, `"active_workers":null`},
		{"E1", vacuumClaim, `"active_workers":0`, `"active_workers":"0"`},
		{"E1", vacuumClaim, `"active_workers":0,`, ""},
		{"E1", vacuumClaim, `"active_workers":0`, `"active_workers":1`},
		{"E1", vacuumClaim, `"tables":2`, `"tables":0`},
		{"E1", vacuumClaim, `"tables":2`, `"tables":2.0`},
		{"E1", vacuumClaim, "}}", "}"},
		{"E2", indexClaim, `"stats_reset":null,`, ""},
		{"E2", indexClaim, `"stats_reset":null`, `"stats_reset":"null"`},
		{"E2", indexClaim, `"zero_local_scans":3`, `"zero_local_scans":2`},
		{"E2", indexClaim, `"replica_usage":"unknown"`, `"replica_usage":null`},
		{"E2", indexClaim, `"cumulative_scans":0`, `"cumulative_scans":3`},
		{"E3", lockClaim, `"oldest_xact_seconds":null`, `"oldest_xact_seconds":0`},
		{"E3", lockClaim, `"waiting_for_lock":1`, `"waiting_for_lock":5`},
		{"E4", zeroCoverage, "review_telemetry_v1", "review_catalog_v1"},
		{"E4", zeroCoverage, "sage.query_rollup_coverage", "sage.query_rollup_hourly"},
		{"E4", zeroCoverage, "review_coverage", "review_hourly"},
		{"E4", zeroCoverage, "2026-12-14", "2026-12-13"},
		{"E4", zeroCoverage, `"observed_hours":0`, `"observed_hours":null`},
		{"E4", zeroCoverage, `"observed_hours":0`, `"observed_hours":1`},
		{"E4", zeroCoverage, `"requested_hours":24`, `"requested_hours":23`},
		{"E4", zeroCoverage, `"rows":[]`, `"rows":[{}]`},
		{"E4", zeroCoverage, `[1,2,3`, `[2,2,3`},
	} {
		c := snapshotChecker()
		e := c.evidence[tc.alias]
		e.Text = strings.Replace(e.Text, tc.before, tc.after, 1)
		e.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(e.Text)))
		if e.Text == c.evidence[tc.alias].Text || c.ground(tc.text, []agentloop.Evidence{e}) == nil {
			t.Errorf("bad receipt allowed or missing mutation %s => %s", tc.before, tc.after)
		}
	}
}

func TestReviewSnapshotScope(t *testing.T) {
	c := snapshotChecker()
	v, idx := c.evidence["E1"], c.evidence["E2"]
	h := c.evidence["E4"]
	wrong := v
	wrong.Text = strings.Replace(wrong.Text, `"tables":2`, `"tables":3`, 1)
	for _, ev := range [][]agentloop.Evidence{
		nil, {idx}, {v, wrong}, {{ID: h.ID, Text: v.Text}}, {{ID: "cand:item", Text: v.Text}},
		{{ID: v.ID + "/more", Text: v.Text}}, {{ID: "", Text: v.Text}},
	} {
		if c.ground(vacuumClaim, ev) == nil {
			t.Fatalf("allowed ambiguous receipt %+v", ev)
		}
	}
	c.known = map[string]map[string]bool{"item": {v.ID: true}}
	got, attack := c.forCandidate("item", []agentloop.Claim{claim(vacuumClaim, "E1")}, "")
	if len(got) != 0 || attack != "" || len(c.dropped) != 1 {
		t.Fatalf("catalog summary scoped to one candidate: %+v", got)
	}
	cited := []agentloop.Evidence{v, idx, h, c.evidence["E3"]}
	for _, text := range []string{
		"Never " + vacuumClaim, vacuumClaim + " Guaranteed safe.", "Tenant " + vacuumClaim,
		strings.Replace(vacuumClaim, "0 active", "2 active", 1),
		strings.Replace(vacuumClaim, "2 tables", "0 tables", 1),
		strings.Replace(vacuumClaim, "0 active", "-0 active", 1),
		strings.Replace(indexClaim, "0 cumulative", "3 cumulative", 1),
		strings.Replace(indexClaim, "3 cataloged", "2 cataloged", 1),
		strings.Replace(lockClaim, "04.709016759Z", "04Z", 1),
		strings.Replace(lockClaim, "5 sessions", "1 sessions", 1),
		strings.Replace(zeroCoverage, "24-hour", "2-hour", 1),
	} {
		if c.ground(text, cited) == nil {
			t.Fatalf("accepted extraneous or borrowed data: %q", text)
		}
	}
}

// A valid receipt may be reused in prose within this review, never borrowed
// from a different run or accepted with a missing or stale content digest.
func TestReviewSnapshotIdentity(t *testing.T) {
	d := deps(&limitedReview{}, nil)
	p, err := newPass(settings(1, "majority"), d, input(t, "db1"))
	if err != nil {
		t.Fatal(err)
	}
	const id = "review/7/1/probe_1"
	e := snapshotChecker().evidence["E1"]
	s := submitted{Report: []reportItem{{Dimension: "risk", Text: vacuumClaim,
		Claims: []agentloop.Claim{claim(vacuumClaim, "E1")}}}}
	for _, tc := range []struct {
		id, digest string
		want       int
	}{
		{id, e.Digest, 1},
		{id, "stale", 0},
		{id, "", 0},
		{e.ID, e.Digest, 0},
		{"review/07/1/probe_1", e.Digest, 0},
		{"review/7/1/history_1", e.Digest, 0},
	} {
		ev := agentloop.Evidence{ID: tc.id, Digest: tc.digest, Text: e.Text}
		o := &runOutcome{attempt: 1}
		o.res.Evidence = map[string]agentloop.Evidence{"E1": ev}
		got := p.checkAnswer(o, s)
		if len(got.reports) != tc.want || len(got.dropped) != 1-tc.want {
			t.Errorf("id=%s accepted=%d dropped=%d", tc.id, len(got.reports), len(got.dropped))
		}
	}
}
