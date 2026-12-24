package modelpass

import (
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/llm"
)

// Exercise the real recorder through a native submission and a length failure.
// The transport test separately verifies the HTTP request and provider isolation.
func TestReviewFirstEffortRecorded(t *testing.T) {
	m := &limitedReview{}
	d := deps(m, nil)
	p, err := newPass(settings(1, "majority"), d, input(t, "db1"))
	if err != nil {
		t.Fatal(err)
	}
	o := runOnce(t.Context(), d, 1, RoleRank, p.rankConfig())
	if o.status != StatusDone || len(m.turns) != 2 || len(o.hashes) != 2 {
		t.Fatalf("status=%s reason=%q turns=%d", o.status, o.reason, len(m.turns))
	}
	for i, opts := range m.turns {
		if !opts.IncludeReasoningInMax || opts.MaxTokens != d.Budget.StepTokens ||
			opts.AfterOutputLimit != (i > 0) || opts.Budget == nil {
			t.Fatalf("wrong reservation or corrective state on turn %d", i)
		}
		checkReviewDigest(t, opts, true)
	}
	plain := &recorder{inner: m, providerHash: "pin", limit: 5000}
	if _, err = plain.ChatWithTools(t.Context(), nil, nil,
		llm.ToolOptions{MaxTokens: 128}); err != nil || len(m.turns) != 3 {
		t.Fatalf("plain turn err=%v turns=%d", err, len(m.turns))
	}
	checkReviewDigest(t, m.turns[2], false)
}

func checkReviewDigest(t *testing.T, opts llm.ToolOptions, want bool) {
	t.Helper()
	baseline, err := promptDigest(nil, nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"ReviewTools":false}`), &opts); err != nil {
		t.Fatal(err)
	}
	other, err := promptDigest(nil, nil, opts)
	if err != nil || (baseline != other) != want {
		t.Fatalf("native effort missing from provenance, want marker=%t err=%v", want, err)
	}
}
