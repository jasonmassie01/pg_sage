package experiment

import (
	"encoding/json"
	"testing"
	"time"
)

// Provider concurrency is covered by TestConcurrentRunsDoNotShareTheSameExperimentSlot.
// Never imply an abandoned clone when the request did not reach creation.
func TestCloneCustodyRequiresProof(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"unapproved", "not_started"}, {"budget", "not_started"},
		{"create", "check_receipt"}, {"destroy", "check_receipt"}, {"complete", "cleaned"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			p := fixture(t)
			switch tc.mode {
			case "unapproved":
				p.runner.Approved = false
			case "budget":
				p.provider.age = 2 * time.Hour
			case "create":
				p.provider.createErr = true
			case "destroy":
				p.provider.destroyErr = true
			}
			got := p.runner.Run(t.Context(), request())
			var out struct {
				State string `json:"clone_state"`
			}
			body, err := json.Marshal(got)
			if err != nil || json.Unmarshal(body, &out) != nil || got.digest() != got.Digest ||
				out.State != tc.want || got.Cleaned != (tc.want == "cleaned") {
				t.Fatalf("got %q with cleanup=%v, want %s", out.State, got.Cleaned, tc.want)
			}
			if tc.want != "cleaned" && got.Proposal != nil {
				t.Fatal("advice survived cleanup uncertainty")
			}
			if tc.want == "not_started" && (got.ReceiptID != 0 || p.provider.destroyed.Load() != 0) {
				t.Fatal("unexpected allocation")
			}
		})
	}
}
