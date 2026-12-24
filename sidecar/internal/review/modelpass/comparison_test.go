package modelpass

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/sre"
)

// The query's total time falls from 100 to 20 ms as its mean doubles. The
// overlapping daily average, database mix and query answer different questions.
// coordinator.TestComparisonClaimReaders checks actual SQL and stored results.
const (
	increaseClaim  = "Time per call increased between comparable windows."
	aggregateClaim = "Database-wide mean execution time per call increased."
	pairReceipt    = `{"profile":"review_telemetry_v1","scope":"current database",` +
		`"topic":"regression","observed_at":"2026-12-15T21:06:04Z","values":{` +
		`"requested_hours":24,"hours":3,"calls":210,"mean_ms":4,` +
		`"end_utc":"2026-12-15T21:00:00+00:00","completed_pair":[` +
		`{"start_utc":"2026-12-15T19:00:00+00:00","calls":100,"exec_ms":100,"mean_ms":1},` +
		`{"start_utc":"2026-12-15T20:00:00+00:00","calls":10,"exec_ms":20,"mean_ms":2}]}}`
	mixReceipt = `{"profile":"review_telemetry_v1","scope":"current database",` +
		`"view":"review_hourly","source":"sage.query_rollup_hourly",` +
		`"start":"2026-12-15T19:00:00+00:00","end":"2026-12-15T21:00:00+00:00",` +
		`"requested_hours":2,"observed_hours":2,"missing_hours_ago":[],` +
		`"reset_rows":0,"excluded_rows":0,"truncated":false,"rows":[` +
		`{"hours_ago":1,"calls":10,"mean_ms":2},{"hours_ago":2,"calls":100,"mean_ms":1}]}`
)

func comparisonEvidence(reader, raw string) agentloop.Evidence {
	return agentloop.Evidence{ID: "review/3/1/" + reader, Text: raw,
		Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))}
}

func checkPerCall(t *testing.T, text string, ok bool, ev ...agentloop.Evidence) {
	t.Helper()
	err := (&checker{runID: 3}).ground(text, ev)
	if ok && err != nil || !ok && !errors.Is(err, errUnsupportedObservation) {
		t.Fatalf("expected supported=%t for %q, got %v", ok, text, err)
	}
}

func TestReviewTimePerCallProbe(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		ok                  bool
	}{
		{"observed", "", "", true},
		{"short prior", `"calls":100,"exec_ms":100`, `"calls":8,"exec_ms":8`, false},
		{"short recent", `"calls":10,"exec_ms":20`, `"calls":9,"exec_ms":18`, false},
		{"prior zero", `"exec_ms":100,"mean_ms":1`, `"exec_ms":0,"mean_ms":0`, false},
		{"same hour", "T19:00", "T20:00", false},
		{"nonadjacent", "T19:00", "T18:00", false},
		{"future", "T21:06", "T20:59", false},
		{"stale pair", "T21:00", "T20:00", false},
		{"wrong scope", "current database", "another database", false},
		{"wrong profile", "review_telemetry_v1", "review_catalog_v1", false},
		{"wrong topic", "regression", "locks", false},
		{"contradictory mean", `"mean_ms":2`, `"mean_ms":1`, false},
		{"null duration", `"exec_ms":20`, `"exec_ms":null`, false},
		{"missing mean", `,"mean_ms":1`, ` `, false},
		{"non-finite duration", `"exec_ms":20`, `"exec_ms":"Infinity"`, false},
		{"missing count", `"calls":10,`, ``, false},
		{"wrong type", `"calls":10,`, `"calls":"10",`, false},
		{"no current comparison", "completed_pair", "past_pair", false},
		{"unknown time", "observed_at", "earlier", false},
		{"malformed", "{", "[", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := strings.ReplaceAll(pairReceipt, tc.before, tc.after)
			checkPerCall(t, increaseClaim, tc.ok, comparisonEvidence("probe_1", raw))
		})
	}
}

func TestReviewTimePerCallDirection(t *testing.T) {
	for _, tc := range []struct {
		text, total, mean string
		ok                bool
	}{
		{"Time per call rose.", "19.999", "1.9999", true},
		{"Time per call doubled.", "19.999", "1.9999", false},
		{"Time per call doubled.", "20", "2", true},
		{"Time per call more than doubled.", "20", "2", false},
		{"Time per call more than doubled.", "21", "2.1", true},
		{"Per-call duration fell.", "0", "0", true},
		{"Mean execution time declined.", "0", "0", true},
		{"Per-call latency increased.", "0", "0", false},
		{"TIME PER CALL HAS INCREASED.", "10", "1", false},
		{"Time per call was unchanged.", "10", "1", true},
		{"Time per call was unchanged.", "10.01", "1.001", false},
		{"Mean time per execution is higher.", "8", "0.8", false},
		{"Execution time per call decreased.", "20", "2", false},
		{"The query regressed.", "19.999", "1.9999", false},
		{"The query regressed.", "20", "2", true},
		{"We saw a rise in mean execution time.", "10", "1", false},
		{"A query regression is confirmed.", "10", "1", false},
		{"Rows rose but time per call fell.", "20", "2", false},
		{"Time per call rose. Check whether lock waits rose.", "10", "1", false},
		{"Time per call rose, but time per call fell.", "20", "2", false},
	} {
		t.Run(tc.text+tc.mean, func(t *testing.T) {
			t.Parallel()
			raw := strings.Replace(pairReceipt, `"exec_ms":20,"mean_ms":2`,
				`"exec_ms":`+tc.total+`,"mean_ms":`+tc.mean, 1)
			checkPerCall(t, tc.text, tc.ok, comparisonEvidence("probe_1", raw))
		})
	}
}

func TestReviewTimePerCallUncertainty(t *testing.T) {
	for _, text := range []string{
		"These observations lack a comparable prior window.",
		"The sample is too small to confirm a regression.",
		"Time per call may have increased. Compare a full workload cycle.",
		"Check whether time per call rose.",
		"Investigate whether the query regressed.",
		"Did time per call increase?",
		"If mean execution time rose, compare row counts.",
		"No evidence that time per call increased.",
		"Too few calls to determine whether time per call increased.",
		"Review parameter mix before assuming a query regression.",
		"Compare the mean time per call with matched workload periods.",
		"An increase in call volume could explain higher total execution time.",
		"Rows per call rose but buffer reads per execution fell.",
		"Total execution time increased while query duration is uncertain.",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			checkPerCall(t, text, true, comparisonEvidence("probe_1", lockSample))
		})
	}
}

func TestReviewTimePerCallProjection(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		ok                  bool
	}{
		{"reverse order", "", "", true},
		{"project total", `"mean_ms":2`, `"exec_ms":20`, true},
		{"hour only", `"hours_ago":1`, `"hour":"2026-12-15T20:00:00+00:00"`, true},
		{"wrong time", `"hours_ago":1`, `"hour":"2026-12-15T19:30:00+00:00"`, false},
		{"null clock", `"hours_ago":1`, `"hours_ago":null`, false},
		{"missing prior", `"hours_ago":2`, `"hours_ago":3`, false},
		{"duplicate", `"hours_ago":2`, `"hours_ago":1`, false},
		{"source", "sage.query_rollup_hourly", "sage.query_rollup_coverage", false},
		{"view", "review_hourly", "review_coverage", false},
		{"start gap", "T19:00", "T18:00", false},
		{"observed", `"observed_hours":2`, `"observed_hours":1`, false},
		{"missing", `"missing_hours_ago":[]`, `"missing_hours_ago":[2]`, false},
		{"null mean", `"mean_ms":1`, `"mean_ms":null`, false},
		{"null total", `"mean_ms":1`, `"mean_ms":1,"exec_ms":null`, false},
		{"sparse", `"calls":10,`, `"calls":8,`, false},
		{"negative", `"mean_ms":1`, `"mean_ms":-1`, false},
		{"reset", `"reset_rows":0`, `"reset_rows":1`, false},
		{"unknown", `"reset_rows":0`, `"reset_rows":null`, false},
		{"missing exclusions", `"excluded_rows":0,`, ``, false},
		{"excluded", `"excluded_rows":0`, `"excluded_rows":1`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := strings.ReplaceAll(mixReceipt, tc.before, tc.after)
			checkPerCall(t, aggregateClaim, tc.ok, comparisonEvidence("history_1", raw))
		})
	}
}

func TestReviewTimePerCallBinding(t *testing.T) {
	good := comparisonEvidence("probe_1", pairReceipt)
	daily := comparisonEvidence("history_1", mixReceipt)
	other := comparisonEvidence("probe_3", lockSample)
	inconsistent := comparisonEvidence("probe_2", strings.Replace(pairReceipt,
		`"exec_ms":20,"mean_ms":2`, `"exec_ms":0,"mean_ms":0`, 1))
	badDigest, wrongRun := good, good
	badDigest.Text += " "
	wrongRun.ID = "review/4/1/probe_1"
	if err := (&checker{}).ground(increaseClaim, nil); !errors.Is(err, sre.ErrUncitedClaim) {
		t.Fatalf("missing citation returned %v", err)
	}
	for _, ev := range [][]agentloop.Evidence{
		{{}}, {daily}, {other}, {badDigest}, {wrongRun}, {good, inconsistent}, {inconsistent, good},
		{{ID: "review/1/1/regression", Text: `{"prior_ms":3,"recent_ms":8}`}},
		{comparisonEvidence("history_1", pairReceipt)}, {comparisonEvidence("probe_1", mixReceipt)},
		{comparisonEvidence("probe_1", `{"values":{"status":"needs_hourly_observations"}}`)},
	} {
		checkPerCall(t, increaseClaim, false, ev...)
	}
	prior := comparisonEvidence("history_2", strings.Replace(mixReceipt, `"calls":10,`, ``, 1))
	recent := comparisonEvidence("history_3", strings.Replace(mixReceipt, `"calls":100,`, ``, 1))
	checkPerCall(t, aggregateClaim, false, prior, recent)
	checkPerCall(t, aggregateClaim, false, good)
	checkPerCall(t, aggregateClaim, true, daily, other)
	checkPerCall(t, increaseClaim, true, other, good, daily)
}

func TestReviewTimePerCallParentAndCandidate(t *testing.T) {
	c := reversibilityFixture(t)
	c.evidence["E5"] = comparisonEvidence("probe_1", lockSample)
	c.evidence["E6"] = comparisonEvidence("probe_2", pairReceipt)
	const safe = "Check whether parameters changed."
	claims := []agentloop.Claim{claim(safe, "E5"), claim(increaseClaim, "E5")}
	kept, attack := c.forCandidate("item", claims, increaseClaim)
	if attack != "" || len(kept) != 1 || kept[0].Text != safe || len(c.dropped) != 2 {
		t.Fatalf("lost sibling or kept attack: %+v %q drops %+v", kept, attack, c.dropped)
	}
	if got := c.reports([]reportItem{{Text: increaseClaim, Claims: claims}}); len(got) > 0 {
		t.Fatalf("invalid report survived with unrelated citation: %+v", got)
	}
	h := c.hypotheses([]hypothesis{{Title: "Compare workload", Kind: "query", Target: "query",
		Rationale: increaseClaim, Claims: claims}})
	if len(h) != 1 || h[0].Rationale != "" || len(h[0].Claims) != 1 || h[0].Claims[0].Text != safe {
		t.Fatalf("unsupported rationale or lost caveat: %+v", h)
	}
	h = c.hypotheses([]hypothesis{{Title: increaseClaim, Kind: "query", Target: "query",
		Claims: claims}})
	if len(h) != 0 || len(c.rejected) != 2 || c.rejected[1].Reason != "ungrounded hypothesis" {
		t.Fatalf("unsupported title survived: %+v, rejections %+v", h, c.rejected)
	}
}

func TestReviewTimePerCallFalseRefutation(t *testing.T) {
	p := pass{byID: map[string]candidate.Candidate{"item": {ID: "item"}},
		kept: map[int]int{}, droppedOf: map[int][]agentloop.DroppedClaim{}}
	m := merged{kept: []keptItem{{id: "item"}}, refuted: map[string]string{}}
	o := runOutcome{attempt: 2}
	o.res.Evidence = map[string]agentloop.Evidence{"E1": comparisonEvidence("probe_1", lockSample)}
	o.res.Final = []byte(`{"refutations":[{"candidate_id":"item","claims":[` +
		`{"text":"Time per call increased.","evidence_ids":["E1"]}]}]}`)
	if err := p.applyRefutations(&o, &m); err != nil || len(m.kept) != 1 || len(m.refuted) != 0 ||
		len(m.dropped) != 1 || m.dropped[0].Reason != agentloop.DropUngrounded ||
		len(m.rejected) != 1 || m.rejected[0].Reason != "uncited refutation" {
		t.Fatalf("unfounded refutation changed recommendation %+v, error %v", m, err)
	}
}

func TestReviewTimePerCallScopeAndQualification(t *testing.T) {
	mix := comparisonEvidence("history_1", mixReceipt)
	query := comparisonEvidence("probe_1", pairReceipt)
	lock := comparisonEvidence("probe_2", lockSample)
	for _, tc := range []struct {
		text   string
		source agentloop.Evidence
		ok     bool
	}{
		{"The query regressed despite a slower database-wide workload.", mix, false},
		{"The query regressed despite a slower database-wide workload.", query, true},
		{"The query's time per call increased with the overall workload.", mix, false},
		{"The statement's mean duration rose in the database-wide sample.", mix, false},
		{"Across all queries, time per call increased.", mix, true},
		{"Across all queries, time per call increased.", query, false},
		{"Did the mix change? Time per call increased.", lock, false},
		{"The plan is stable, but per-call execution time went up.", lock, false},
		{"Time per call has risen.", lock, false},
		{"The mean duration was longer.", lock, false},
		{"Time per call was down.", query, false},
		{"Per‑call latency rose.", lock, false},
		{"The query became slower.", lock, false},
		{"A verified query regression.", lock, false},
		{"No evidence that mean execution time per call increased.", lock, true},
		{"Cannot conclude that time per call rose.", lock, true},
		{"A possible rise in mean duration warrants investigation.", lock, true},
		{"Time per call may have risen.", lock, true},
		{"A duration rise is possible. Did mean time per call increase?", lock, true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			checkPerCall(t, tc.text, tc.ok, tc.source)
		})
	}
}

func TestReviewTimePerCallHistoryBoundaries(t *testing.T) {
	longer := strings.NewReplacer("T19:00", "T18:00", `"requested_hours":2`, `"requested_hours":3`,
		`"missing_hours_ago":[]`, `"missing_hours_ago":[3]`).Replace(mixReceipt)
	for _, tc := range []struct {
		name, raw string
		ok        bool
	}{
		{"older gap", longer, true},
		{"recent gap", strings.Replace(longer, "[3]", "[1]", 1), false},
		{"unknown oldest", strings.Replace(longer, "[3]", "[4]", 1), false},
		{"mixed clock", strings.Replace(mixReceipt, `"hours_ago":1`,
			`"hours_ago":1,"hour":"2026-12-15T19:00:00+00:00"`, 1), false},
		{"absent duration", strings.Replace(mixReceipt, `,"mean_ms":1`, ``, 1), false},
		{"negative total", strings.Replace(mixReceipt, `"mean_ms":1`, `"exec_ms":-1`, 1), false},
		{"total only", strings.Replace(mixReceipt, `"mean_ms":1`, `"exec_ms":100`, 1), true},
		{"older projection", strings.NewReplacer("T19:00", "T18:00",
			`"requested_hours":2`, `"requested_hours":3`, `"observed_hours":2`, `"observed_hours":3`,
			`"rows":[`, `"rows":[{"hours_ago":3,"calls":0,"mean_ms":null},`).Replace(mixReceipt), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkPerCall(t, aggregateClaim, tc.ok, comparisonEvidence("history_1", tc.raw))
		})
	}
}

func TestReviewTimePerCallNoRoundingAcrossCutoff(t *testing.T) {
	raw := strings.Replace(pairReceipt, `"calls":10,"exec_ms":20`,
		`"calls":16,"exec_ms":31.999999999999996`, 1)
	e := comparisonEvidence("probe_1", raw)
	checkPerCall(t, increaseClaim, true, e)
	checkPerCall(t, "Time per call doubled.", false, e)
}
