package agenttools

import (
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/facts"
)

func TestAgentMarkRecordsSourceAndObservation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)
	req := MarkRequest{Kind: "table", Subject: "app.orders", Mark: MarkExempt, Evidence: "in use"}
	clock := func() time.Time { return now }
	p, err := markProposal(req, "mcp:test", clock)
	if err != nil || p.Type != facts.TypeDoNotTouch || p.Source != facts.SourceAgent ||
		len(p.Evidence) != 1 || !p.Evidence[0].ObservedAt.Equal(now) {
		t.Fatalf("invalid observation: %+v %v", p, err)
	}
	for _, actor := range []string{"", " "} {
		if _, err := markProposal(req, actor, clock); !errors.Is(err, ErrInvalid) {
			t.Fatalf("actor %q: %v", actor, err)
		}
	}
	req.Mark = "allow"
	if _, err := markProposal(req, "mcp:test", clock); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown mark: %v", err)
	}
}
