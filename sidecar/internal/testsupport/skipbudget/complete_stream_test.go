package skipbudget

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"
)

// Interleave workers to ensure a second package cannot supply the missing result.
// The in-memory readers share no state. Reader errors are covered by TestCheckReadError.
func TestRequireCompleteStream(t *testing.T) {
	const parent = "TestDocumentedQuickStart"
	const spec = "e2e " + parent
	start := event("start", "e2e", "", "")
	run := event("run", "e2e", parent, "")
	child := event("run", "e2e", parent+"/sub", "") +
		event("pass", "e2e", parent+"/sub", "")
	pass := event("pass", "e2e", parent, "")
	end := event("pass", "e2e", "", "")
	other := event("start", "another", "", "") +
		event("run", "another", parent, "") + event("pass", "another", parent, "") +
		event("pass", "another", "", "")
	for name, input := range map[string]string{
		"missing run":    start + pass + end,
		"child only":     start + child + end,
		"missing parent": start + run + child + other + end,
		"unfinished":     start + run + child + pass,
		"parent fails":   start + run + child + event("fail", "e2e", parent, "") + end,
		"parent skips":   start + run + child + event("skip", "e2e", parent, "") + end,
		"after package":  start + run + end + pass,
		"missing start":  other + run + pass + end,
		"reversed":       start + pass + run + end,
	} {
		r := requireCheck(t, input, spec)
		if len(r.Unmet) != 1 || r.Unmet[0].Spec != spec {
			t.Errorf("%s satisfied the named journey with incomplete evidence: %+v", name, r)
		}
	}
	for _, input := range []string{start + run + child + other + pass + end,
		start + run + pass + event("run", "e2e", "TestOther", "") +
			event("fail", "e2e", "TestOther", "") + event("fail", "e2e", "", "")} {
		if r := requireCheck(t, input, spec); len(r.Unmet) != 0 {
			t.Errorf("missed the journey's own pass in a completed package: %+v", r)
		}
	}
}

func TestCheckReadError(t *testing.T) {
	problem := errors.New("incomplete stream")
	_, err := Check(iotest.ErrReader(problem), nil, Options{})
	if !errors.Is(err, problem) || !strings.Contains(err.Error(), "read go test") {
		t.Fatalf("wanted a wrapped stream read error, got %v", err)
	}
}
