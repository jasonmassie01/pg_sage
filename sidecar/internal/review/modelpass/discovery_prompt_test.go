package modelpass

import (
	"strings"
	"testing"
)

// These pure prompt builders have no shared mutable state or external calls.
// A discovery review must finish even when its final observation is inconclusive.
func TestDiscoverySubmissionContract(t *testing.T) {
	p := &pass{}
	if strings.Contains(p.systemPrompt(), "submit_review") {
		t.Fatal("discovery-only instruction leaked into candidate ranking")
	}
	p.in.Discovery = true
	prompt := p.systemPrompt()
	for _, want := range []string{finalName, `{"ranking":[]}`, "last turn",
		"evidence aliases", "Never change or approve", "competing explanation"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("missing discovery constraint %q", want)
		}
	}
	if DiscoveryVersion != "review-discovery/8" {
		t.Errorf("update prompt provenance, got %q", DiscoveryVersion)
	}
	answer, err := decodeReview([]byte(`{"ranking":[]}`))
	if err != nil || answer.Ranking == nil || len(answer.Ranking) != 0 ||
		len(answer.Hypotheses)+len(answer.Report)+len(answer.Links) != 0 {
		t.Errorf("invalid discovery abstention: %+v, %v", answer, err)
	}
}
