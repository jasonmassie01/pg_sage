package main

import (
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// Keep these serial. Startup loads the encryption key into process configuration.
// The negative path must never fall back to an unmasked provider request.
func TestScheduledReviewIdentifierKey(t *testing.T) {
	useSignerGlobals(t, "standalone", "")
	rt := boundaryRuntime(t, "review_key")
	steadyHours(t, rt)
	hits := attachReviewProvider(t, rt)
	rt.cfg.Review.ModelPass = config.ReviewModelPassOn
	rt.cfg.Review.HashIdentifiers = true
	v := scheduleBoundary(t, rt, 18)
	requireReviewFailure(t, v, "model", "identifier_key", false)
	requireReviewStage(t, v, "candidates", "done")
	requireStageSkips(t, v, "upstream_failure", v.Reason, "decision", "experiment", "proposal")
	s := requireReviewStage(t, v, "failure", "failed")
	var out struct {
		Class string `json:"error_class"`
		Retry *bool  `json:"retryable"`
		Phase string `json:"phase"`
	}
	if err := json.Unmarshal(s.Output, &out); err != nil || out.Class != "identifier_key" ||
		out.Retry == nil || *out.Retry || out.Phase != "model review" || v.State != "failed" ||
		!strings.Contains(v.Reason, "encryption_key") || hits.Load() != 0 || v.Usage.Runs != 0 ||
		v.RemainingTokens != rt.cfg.Review.DeepReview.MaxTokens || v.Plan != nil {
		t.Fatalf("absent key must prevent model access: state=%s hits=%d failure=%+v err=%v",
			v.State, hits.Load(), out, err)
	}
	// Restore the control key. Only a fresh investigation should be able to send.
	cfg.EncryptionKey = rand.Text()
	fresh := scheduleBoundary(t, rt, 19)
	requireDiscovery(t, rt, fresh)
	if fresh.RunID == v.RunID || hits.Load() != 2 {
		t.Fatalf("expected one new two-turn review, requests=%d", hits.Load())
	}
	noReviewEffect(t, rt)
}
