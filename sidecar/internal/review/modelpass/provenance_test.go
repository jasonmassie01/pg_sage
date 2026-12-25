package modelpass

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/llm"
)

// Pure digest calculation. Each parallel run has its own recorder.
// Scheduled HTTP integration checks the actual provider boundary and stored calls.
func TestRequestDigestBindsMessagesToolSchemasAndLimits(t *testing.T) {
	msg := []llm.Message{{Role: "user", Content: "synthetic confidential fixture"}}
	tools := []llm.ToolSpec{{Name: "probe", Parameters: json.RawMessage(`{"type":"object"}`)}}
	opts := llm.ToolOptions{MaxTokens: 101}
	digest := func() string {
		h, err := promptDigest(msg, tools, opts)
		if err != nil || len(h) != 64 || strings.Contains(h, "synthetic") {
			t.Fatalf("digest %q %v", h, err)
		}
		return h
	}
	h := digest()
	if digest() != h {
		t.Fatal("unstable digest")
	}
	msg[0].Content += "?"
	h2 := digest()
	opts.MaxTokens = 102
	h3 := digest()
	tools[0].Name = "other"
	if h == h2 || h2 == h3 || h3 == digest() {
		t.Fatal("unbound prompt, budget or tool")
	}
	tools[0].Parameters = json.RawMessage("{")
	if bad, err := promptDigest(msg, tools, opts); bad != "" || err == nil {
		t.Fatalf("malformed tool recorded: %s %v", bad, err)
	}
	if h, err := promptDigest(nil, nil, llm.ToolOptions{}); err != nil || len(h) != 64 {
		t.Fatalf("empty digest: %s %v", h, err)
	}
}
