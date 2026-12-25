package handoff

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/followup"
)

// This advisory projection has no shared state. The API and followup integration
// fixtures exercise the live history bindings, budget, permissions and time cutoffs.
func TestPeerWorkCanQualifyAnEarlierWatch(t *testing.T) {
	b := Brief{Owner: "none", Task: "none", Change: "settled", ActionID: "43",
		Comparison: &Comparison{QueryID: "-9"}, Detail: "Earlier watch."}
	w := &followup.Window{State: "partial", Peers: &followup.Peers{
		Matched: 2, Observed: 3, Slower: 1, Slowest: &followup.Peer{
			QueryID: "42", BeforeMS: 50, AfterMS: 100, TimeChangeMS: 30000}}}
	r := &followup.Report{ActionID: "43", QueryID: "-9", Observation: w}
	if v := b.WithFollowup(r); v.Task != "inspect" || v.Owner != "operator" ||
		v.Change != "settled" || !strings.Contains(v.Detail, "Earlier watch.") ||
		!strings.Contains(v.Heading, "peer") || !strings.Contains(v.Detail, "42") {
		t.Fatalf("reconcile peers %+v", v)
	}
	w.Peers.Slowest.TimeChangeMS = 29999.9
	if v := b.WithFollowup(r); !reflect.DeepEqual(v, b) {
		t.Fatalf("trivial alarm %+v", v)
	}
	w.Target = &followup.Shift{BeforeMS: 10, AfterMS: 20, AfterCalls: "100"}
	if v := b.WithFollowup(r); v.Task != "inspect" || !strings.Contains(v.Heading, "target") {
		t.Fatalf("target contradicts completed watch %+v", v)
	}
	w.Target.AfterMS = 19.999
	if v := b.WithFollowup(r); !reflect.DeepEqual(v, b) {
		t.Fatalf("false threshold %+v", v)
	}
	w.Target.BeforeMS = 0
	if v := b.WithFollowup(r); !reflect.DeepEqual(v, b) {
		t.Fatalf("zero baseline %+v", v)
	}
}

func TestLateObservationCannotDismissRecoveryOrUnrelatedFailure(t *testing.T) {
	b := Brief{Owner: "none", Task: "none", Change: "settled", ActionID: "43",
		Comparison: &Comparison{QueryID: "-9"}}
	w := &followup.Window{State: "measured", Target: &followup.Shift{BeforeMS: 10, AfterMS: 20}}
	r := followup.Report{ActionID: "43", QueryID: "-9", Observation: w}
	for _, c := range []*followup.Report{
		nil, {}, {ActionID: "44", QueryID: "-9", Observation: w},
		{ActionID: "43", QueryID: "9", Observation: w},
		{ActionID: "43", QueryID: "-9", Observation: w, Recovery: w},
		{ActionID: "43", QueryID: "-9", Observation: w, Problem: "stale"},
	} {
		if v := b.WithFollowup(c); !reflect.DeepEqual(v, b) {
			t.Errorf("untrusted measurement %+v", v)
		}
	}
	for _, task := range []string{"recover", "verify", "observe", "review", "inspect"} {
		b.Task = task
		if v := b.WithFollowup(&r); !reflect.DeepEqual(v, b) {
			t.Errorf("lost %s to a measurement %+v", task, v)
		}
	}
}
