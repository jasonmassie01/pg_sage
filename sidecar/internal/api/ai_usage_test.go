package api

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/llm"
)

// The snapshot is a value-only projection. A fresh install has no loss to report.
func TestAIHomeNeedsPriorSuccessAndUnrecoveredFailure(t *testing.T) {
	t.Parallel()
	now := time.Now()
	earlier := now.Add(-time.Minute)
	s := llm.ClientStatus{Enabled: true, CircuitOpen: true, LastErrorAt: &now, LastErrorClass: "auth"}
	clients := map[string]llm.ClientStatus{"general": s}
	if aiHealth(clients) != nil {
		t.Fatal("new setup reported an outage")
	}
	s.LastSuccessAt = &earlier
	clients["general"] = s
	if p := aiHealth(clients); p == nil || p.Code != "auth" || p.Retry {
		t.Fatalf("wrong problem: %+v", p)
	}
	s.LastSuccessAt = &now
	s.LastErrorAt = &earlier
	clients["general"] = s
	if aiHealth(clients) != nil {
		t.Fatal("resolved failure remained on Home")
	}
}
