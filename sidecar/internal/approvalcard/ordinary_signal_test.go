package approvalcard

import (
	"strings"
	"testing"
)

// Pure card projection. A change in statement must invalidate the old card
// even between the finding refresh and recommendation revision.
func TestOrdinarySignalCardShowsAndBindsStatement(t *testing.T) {
	a := queued(7, "cancel_backend", "SELECT pg_cancel_backend(5151)", "", "moderate")
	f := sreFinding(float64(5151), "2026-11-09T08:30:00Z")
	f.Category = "lock_chain"
	query := "2026-11-09T08:32:01Z"
	target := f.Detail["signal_target"].(map[string]any)
	target["query_start"] = query
	f.Detail["query"] = "sensitive statement"
	f.Detail["signal_generation"] = "v1:" + strings.Repeat("a", 64)
	build := func() Card {
		return Assemble(Inputs{Database: "orders", Action: a, Finding: f, Now: now})
	}
	c := build()
	if len(c.Targets) != 1 || !strings.Contains(c.Targets[0], query) ||
		strings.Contains(c.Targets[0], "sensitive") || strings.Contains(c.Targets[0], "v1:") {
		t.Fatal("operator cannot distinguish the intended statement safely")
	}
	f.Detail["signal_generation"] = "v1:" + strings.Repeat("b", 64)
	if c.CardHash == build().CardHash {
		t.Fatal("refreshed evidence left the old card actionable")
	}
}
