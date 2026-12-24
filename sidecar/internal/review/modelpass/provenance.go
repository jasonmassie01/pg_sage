package modelpass

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/pg-sage/sidecar/internal/llm"
)

const ToolPolicy = "review-readers/11"

// Trace describes exactly one run. Do not copy message text, provider endpoints,
// budget callbacks or credentials into the operator report.
type Trace struct {
	ProviderHash  string   `json:"provider_sha256,omitempty"`
	RevisionHash  string   `json:"response_revision_sha256,omitempty"`
	Attempt       int      `json:"attempt"`
	Model         string   `json:"model"`
	Role          string   `json:"role"`
	PromptVersion string   `json:"prompt_version"`
	PackHash      string   `json:"model_pack_hash"`
	ToolPolicy    string   `json:"tool_policy"`
	Protocol      string   `json:"protocol"`
	Status        string   `json:"status"`
	MaxSteps      int      `json:"max_steps"`
	MaxCalls      int      `json:"max_calls"`
	MaxTokens     int      `json:"max_tokens"`
	StepTokens    int      `json:"step_tokens"`
	Hashes        []string `json:"prompt_sha256"`
}

func promptDigest(msgs []llm.Message, tools []llm.ToolSpec, opts llm.ToolOptions) (string, error) {
	raw, err := json.Marshal(struct {
		Messages             []llm.Message
		Tools                []llm.ToolSpec
		Choice               llm.ToolChoice
		MaxTokens, Reasoning int
		TotalOutputCap       bool
		ProviderHash         string
		ReviewTools          bool `json:",omitempty"`
		AfterOutputLimit     bool `json:",omitempty"`
	}{msgs, tools, opts.ToolChoice, opts.MaxTokens, opts.ReasoningTokens,
		opts.IncludeReasoningInMax, opts.ProviderHash, opts.ReviewTools, opts.AfterOutputLimit})
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}

func (p *pass) trace(r RunRecord, o runOutcome) Trace {
	b := p.d.Budget
	return Trace{Attempt: r.Attempt, Model: r.Model, Role: r.Role, PromptVersion: r.PromptVersion,
		ProviderHash: p.d.ProviderHash, RevisionHash: o.revision,
		PackHash: r.PackHash, ToolPolicy: ToolPolicy, Protocol: string(p.d.Protocol),
		Status: r.Status, MaxSteps: b.MaxSteps, MaxCalls: b.MaxCalls, MaxTokens: b.MaxTokens,
		StepTokens: b.StepTokens, Hashes: o.hashes}
}
