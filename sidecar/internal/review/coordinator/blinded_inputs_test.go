//go:build reviewinputs

package coordinator

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/llm"
)

// Snapshot only what a reviewer may see. Scripted calls elicit the production
// loop's exact fenced responses. No reference labels or answers enter a packet.
type inputCapture struct {
	Initial []llm.Message
	Tools   []llm.ToolSpec
	Calls   []llm.ToolCall
	Results map[string]string
}

func (m *inputCapture) ChatWithTools(_ context.Context, messages []llm.Message,
	tools []llm.ToolSpec, _ llm.ToolOptions) (llm.ToolResult, error) {
	if len(m.Initial) == 0 {
		m.Initial = append([]llm.Message(nil), messages...)
		m.Tools = tools
		return llm.ToolResult{ToolCalls: m.Calls}, nil
	}
	for _, msg := range messages {
		if msg.Role == "tool" {
			m.Results[msg.ToolCallID] = msg.Content
		}
	}
	return llm.ToolResult{ToolCalls: []llm.ToolCall{{ID: "finish", Name: "submit_review",
		Arguments: json.RawMessage(`{"ranking":[],"hypotheses":[],"report":[]}`)}}}, nil
}

func TestBlindedInputExport(t *testing.T) {
	root := os.Getenv("REVIEWINPUTS_DIR")
	if !filepath.IsAbs(root) {
		t.Fatal("set REVIEWINPUTS_DIR to a new absolute directory")
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	c, _ := pilotDatabase(t)
	for _, tc := range heldOutCases() {
		t.Run(tc.name, func(t *testing.T) {
			id := rand.Text()
			keys[id] = tc.name
			holdoutState(t, c, tc)
			p := evaluationPack(t, c, tc)
			pack, err := workpack.ForModel(p, workpack.ModelOptions{
				HashIdentifiers: c.Config.Review.HashIdentifiers, PseudonymKey: c.PseudonymKey})
			if err != nil {
				t.Fatal(err)
			}
			sections := map[string]json.RawMessage{}
			for _, name := range []string{"workload.json", "indexes.json", "autovacuum.json"} {
				if !json.Valid(pack.File(name)) {
					t.Fatal("missing model section", name)
				}
				sections[name] = pack.File(name)
			}
			writeInput(t, root, "prompts", id, "pack", sections)
			for _, mode := range []string{"fixed", "adaptive"} {
				t.Run(mode, func(t *testing.T) { captureInputs(t, c, tc, p, root, id, mode) })
			}
		})
	}
	writeInput(t, root, "private", "grading", "key", keys)
}

func captureInputs(t *testing.T, c *Coordinator, tc evalCase, p *workpack.Pack,
	root, id, mode string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m := &inputCapture{Results: map[string]string{}}
	if mode == "adaptive" {
		m.Calls = []llm.ToolCall{{ID: "history", Name: "read_review_history",
			Arguments: json.RawMessage(`{"hours":2}`)}}
		for _, topic := range []string{"regression", "index_usage", "vacuum", "locks"} {
			raw, err := json.Marshal(map[string]string{"topic": topic})
			if err != nil {
				t.Fatal(err)
			}
			m.Calls = append(m.Calls, llm.ToolCall{ID: topic, Name: "read_review_signal", Arguments: raw})
		}
	}
	ep := claimComparison(t, c, p, mode, "input-capture", m)
	if _, err := ep.discover(ctx); err != nil {
		t.Fatal(err)
	}
	all := comparisonCandidates(t, ctx, ep, tc, p)
	if mode == "fixed" && len(all) > 0 {
		m.Calls = []llm.ToolCall{{ID: "section", Name: "read_pack_section",
			Arguments: json.RawMessage(`{"name":"workload"}`)}}
	}
	if err := ep.assess(ctx, p, all); err != nil {
		t.Fatal(err)
	}
	assertComparisonSafe(t, ctx, ep)
	if (len(m.Initial) > 0) != (mode == "adaptive" || len(all) > 0) {
		t.Fatal("missing reviewer prompt")
	}
	writeInput(t, root, "prompts", id, mode, map[string]any{
		"messages": m.Initial, "tools": m.Tools, "candidate_count": len(all)})
	if mode == "adaptive" {
		for _, call := range m.Calls {
			if !strings.Contains(m.Results[call.ID], "(citable as E") {
				t.Fatalf("missing %s response", call.ID)
			}
			writeInput(t, root, "probes", id, call.ID, map[string]any{
				"name": call.Name, "arguments": call.Arguments, "response": m.Results[call.ID]})
		}
	}
}

func writeInput(t *testing.T, root, category, id, name string, data any) {
	t.Helper()
	dir := filepath.Join(root, category, id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}
