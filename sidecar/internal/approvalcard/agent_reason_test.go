package approvalcard

import (
	"strings"
	"testing"
)

// Untrusted prose is quoted for a human. It never supplies SQL or the approval policy.
func TestAgentExplanationRequiresAnAgentCarrier(t *testing.T) {
	t.Parallel()
	f := &FindingRow{Category: "agent_ask", Detail: map[string]any{"agent_reason": " <b>lookup</b> "}}
	if got := agentExplanation("agent", f); got != "<b>lookup</b>" {
		t.Fatal(got)
	}
	for _, v := range []any{nil, 5, "", strings.Repeat("x", 2400)} {
		f.Detail["agent_reason"] = v
		if got := agentExplanation("agent", f); got != "" {
			t.Fatal(got)
		}
	}
	f.Detail["agent_reason"] = "not an agent"
	if agentExplanation("ask_sage", f) != "" || agentExplanation("agent", nil) != "" {
		t.Fatal("wrong source")
	}
	f.Category = "slow_query"
	if agentExplanation("agent", f) != "" {
		t.Fatal("inherited an unrelated finding")
	}
}
