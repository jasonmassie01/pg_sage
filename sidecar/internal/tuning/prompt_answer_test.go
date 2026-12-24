package tuning

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Verify the actual instructions after the case data. A database string that
// looks like a citation must not satisfy the prompt contract.
func TestPacket_ProposalFieldTypes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	pk := ordersPacket(t, h, nil)
	_, instructions, ok := strings.Cut(pk.Text, "</data>")
	if !ok {
		t.Fatal("missing end of case data")
	}
	for _, s := range []string{
		"rationale string", "nonempty array of ID strings",
		"evidence_id", "expected_change_pct", "JSON number", "except for an index drop",
		`"evidence":["S1"]`,
	} {
		if !strings.Contains(instructions, s) {
			t.Errorf("proposal instructions lack %q", s)
		}
	}
	if pk.Evidence["S1"].Kind != "statement" {
		t.Fatal("citation example must refer to the case")
	}
}

func TestPacket_CitationExampleRequiresVisibleEvidence(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cur := &collector.Snapshot{Tables: []collector.TableStats{table("public", "orders", 10, 3)}}
	c := Case{Tables: []string{"public.orders"}}
	pk := h.agent.packetFor(context.Background(), c, cur, Workload{}, nil, nil)
	if pk.Evidence["T1"].Kind != "table" || !strings.Contains(pk.Text, `"evidence":["T1"]`) ||
		strings.Contains(pk.Text, `"evidence":["S1"]`) {
		t.Fatalf("table-only packet needs a real table citation: %s", pk.Text)
	}
	cut := bigCasePacket(t, 16)
	if len(cut.Evidence) != 0 || strings.Contains(cut.Text, `"evidence":[`) {
		t.Fatalf("a truncated packet must not invent a citation: %s", cut.Text)
	}
	h.agent.settings.Allowed = nil
	empty := ordersPacket(t, h, nil)
	if strings.Contains(empty.Text, `"evidence":[`) ||
		!strings.Contains(empty.Text, `"proposals":[]`) {
		t.Fatalf("no types allowed, expected an empty proposals list: %s", empty.Text)
	}
}

func TestParseAnswer_SingleCitationNeedsAnArray(t *testing.T) {
	t.Parallel()
	// No live database dependency. The production decoder must reject
	// malformed evidence before the proposal can reach any SQL checks.
	const prefix = `{"proposals":[{"type":"guc","name":"work_mem","value":"8MB",` +
		`"rationale":"temp spills","expected_change_pct":-10,"evidence":`
	for _, bad := range []string{`"S1"`, `"S1,R1"`, `["S1",3]`, `{"id":"S1"}`} {
		ans, err := ParseAnswer(prefix + bad + `}]}`)
		if !errors.Is(err, ErrMalformedAnswer) || len(ans.Proposals) != 0 {
			t.Errorf("evidence %s produced %d proposals with %v", bad, len(ans.Proposals), err)
		}
	}
	a, err := ParseAnswer(prefix + `["S1"]}]}`)
	if err != nil || len(a.Proposals) != 1 {
		t.Fatalf("single citation: %v, %+v", err, a)
	}
	p := a.Proposals[0]
	if len(p.Evidence) != 1 || p.Evidence[0] != "S1" || p.ExpectedChangePct == nil ||
		*p.ExpectedChangePct != -10 || p.Rationale != "temp spills" {
		t.Fatalf("wrong typed fields: %+v", p)
	}
}
