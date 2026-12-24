package modelpass

import (
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// A synthetic provider replay asserted the measurement twice outside its
// primary claim. Labelling the cause a hypothesis did not qualify the premise.
const (
	comparisonTitle = "Recent per-call latency increase amid workload volume shift"
	comparisonCause = "Hypothesis: a workload shift toward heavier parameter values or " +
		"plan degradation caused higher execution time per call in the recent completed " +
		"window; test by capturing execution plans and buffer statistics."
	followUp = "Check parameter mix before attributing the observed volume change."
)

// These tests exercise the same checker used for ranking, reports and hypotheses.
// The SQL-backed tests in coordinator cover the real readers and saved results.
func TestReviewComparisonParents(t *testing.T) {
	sparse := strings.NewReplacer(`"calls":10,`, `"calls":8,`, `"mean_ms":2`, `"mean_ms":100`).
		Replace(mixReceipt)
	c := checker{runID: 3, evidence: map[string]agentloop.Evidence{
		"E1": comparisonEvidence("history_1", sparse),
		"E2": comparisonEvidence("probe_1", pairReceipt),
		"E3": comparisonEvidence("probe_2", lockSample),
	}}
	claims := []agentloop.Claim{claim(increaseClaim, "E1"), claim(followUp, "E1")}
	keep := hypothesis{Title: "Transient waits remain unverified", Kind: "contention", Target: "locks",
		Claims: []agentloop.Claim{claim("Check for waits during a matching period.", "E3")}}
	doubt := hypothesis{Title: "Possible per-call latency increase", Kind: "query",
		Target:    "read workload",
		Rationale: comparisonCause, Claims: claims}
	bad := doubt
	bad.Title = comparisonTitle
	valid := bad
	valid.Claims = []agentloop.Claim{claim(increaseClaim, "E2")}
	got := c.hypotheses([]hypothesis{keep, bad, doubt, valid})
	if len(got) != 3 || got[0].Title != keep.Title || got[1].Title != doubt.Title ||
		got[1].Rationale != "" || len(got[1].Claims) != 1 || got[1].Claims[0].Text != followUp ||
		got[2].Title != valid.Title || got[2].Rationale != valid.Rationale ||
		len(got[2].Claims) != 1 || !slices.Equal(got[2].Claims[0].Aliases, []string{"E2"}) {
		t.Fatalf("wrong retained hypotheses: %+v", got)
	}
	if len(c.rejected) != 1 || c.rejected[0].Item != bad.Title ||
		c.rejected[0].Reason != "ungrounded hypothesis" {
		t.Fatalf("expected one unsupported hypothesis: %+v", c.rejected)
	}
	var dropped []string
	for _, d := range c.dropped {
		if d.Reason != agentloop.DropUngrounded {
			t.Fatalf("unexpected drop %+v", d)
		}
		dropped = append(dropped, d.Text)
	}
	want := []string{increaseClaim, comparisonTitle, increaseClaim, clip(comparisonCause, 200)}
	if !slices.Equal(dropped, want) {
		t.Fatalf("drops: %+v, want %+v", dropped, want)
	}
}

func TestReviewComparisonNouns(t *testing.T) {
	up := comparisonEvidence("probe_1", pairReceipt)
	down := comparisonEvidence("probe_2", strings.Replace(pairReceipt,
		`"exec_ms":20,"mean_ms":2`, `"exec_ms":5,"mean_ms":0.5`, 1))
	lock := comparisonEvidence("probe_3", lockSample)
	for _, text := range []string{
		comparisonTitle, comparisonCause,
		"An execution time per call increase accompanied the parameter shift.",
		"Higher per-call execution time accompanied the mix change.",
		"The workload shift increased the time per call.",
		"Elevated per-call latency after deployment",
		"Read traffic experienced higher mean latency.",
		"Recent per-call latency spike",
		"Rising per-call latency alongside temporary writes",
		"A per-call latency regression preceded the deployment.",
		"Mean execution time worsened between the completed windows.",
		"Longer execution time per call than in the prior window.",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			checkPerCall(t, text, false, lock)
			checkPerCall(t, text, false, down)
			checkPerCall(t, text, true, up)
		})
	}
	for _, text := range []string{
		"Observed lower per-call latency",
		"The index led to decreased time per call.",
		"Execution time per call reduction",
		"Recent per-call duration improvement",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			checkPerCall(t, text, false, lock)
			checkPerCall(t, text, false, up)
			checkPerCall(t, text, true, down)
		})
	}
}

func TestReviewComparisonPreservesUncertaintyAndScope(t *testing.T) {
	lock := comparisonEvidence("probe_1", lockSample)
	for _, text := range []string{
		"Possible per-call latency increase",
		"Potential recent per-call latency increase",
		"Unverified increase in mean execution time after the reset",
		"Per-call latency increase remains unconfirmed.",
		"Insufficient evidence of a per-call latency increase.",
		"Check whether higher per-call execution time persists.",
		"Could higher execution time per call explain these waits?",
		"Missing data prevents confirming a per-call latency increase.",
		"Heavy sorts could lead to higher execution time per call.",
		"An index might improve response time and yield lower execution time per call.",
		"The optimizer predicts lower execution time per call.",
		"Workload shifted toward higher call volume while total execution time increased.",
		"Rising rows per call and higher total execution time",
		"Check for contention and investigate a possible per-call latency rise.",
		"Per-call latency increase cannot be established without adjacent measurements.",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			checkPerCall(t, text, true, lock)
		})
	}
	wide := comparisonEvidence("history_1", mixReceipt)
	query := comparisonEvidence("probe_2", pairReceipt)
	checkPerCall(t, "Recent database-wide per-call latency increase", true, wide)
	checkPerCall(t, "Recent database-wide per-call latency increase", false, query)
	checkPerCall(t, comparisonTitle, false, wide)
	checkPerCall(t, "The query experienced higher mean latency.", true, query)
	checkPerCall(t, "The query experienced higher mean latency.", false, wide)
}

// A comparison with the broader family is not an assertion that a matched
// predecessor exists. Keep this explicit reset warning and its distinct subject.
func TestReviewComparisonOtherBaseline(t *testing.T) {
	work := agentloop.Evidence{ID: "workload/family/search",
		Text: `workload/family/search {"id":"workload/family/search","calls":200,"exec_ms":840}`}
	one := strings.NewReplacer(`"observed_hours":2`, `"observed_hours":1`,
		`"missing_hours_ago":[]`, `"missing_hours_ago":[2]`, `"reset_rows":0`, `"reset_rows":1`,
		`"excluded_rows":0`, `"excluded_rows":1`,
		`{"hours_ago":1,"calls":10,"mean_ms":2},{"hours_ago":2,"calls":100,"mean_ms":1}`,
		`{"hours_ago":1,"calls":100,"exec_ms":740}`).Replace(mixReceipt)
	reader := comparisonEvidence("history_1", one)
	const sentence = "A counter reset excluded a prior hourly row while the latest completed " +
		"hour holds a higher mean execution time than the overall workload aggregate."
	checkPerCall(t, sentence, true, work, reader)
	checkPerCall(t, "The latest hour shows higher mean execution time than the prior hour.",
		false, work, reader)
}

func TestReviewComparisonSeparateQualifiers(t *testing.T) {
	same := comparisonEvidence("probe_1", strings.Replace(pairReceipt,
		`"exec_ms":20,"mean_ms":2`, `"exec_ms":10,"mean_ms":1`, 1))
	up := comparisonEvidence("history_1", mixReceipt)
	const note = "Read traffic rose with stable per-call latency, though coverage gaps " +
		"leave overall workload visibility incomplete."
	const reversed = "Database-wide mean duration rose, while the query sample was limited."
	checkPerCall(t, note, true, same)
	checkPerCall(t, note, false, up)
	checkPerCall(t, reversed, true, up)
	checkPerCall(t, "Higher execution time per call, while database-wide metrics are missing.",
		false, up)
	checkPerCall(t, "The query regressed compared with the overall workload mean.", false, up)
}
