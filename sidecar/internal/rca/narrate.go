package rca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/llm/prose"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/sre"
)

// Incident narration (Sage SRE M0). Detection never depends on the LLM:
// every incident_detected / incident_escalated notification carries the
// deterministic summary. A validated rewrite is stored separately for
// incident details after the page is submitted.

// Narration sources.
const (
	NarrationLLM           = "llm"
	NarrationDeterministic = "deterministic"
)

// Budget for one narration (AI-SRE-SPEC §11: 2 model turns, 16k input
// and 4k output tokens) and for one persistence cycle.
const (
	narrationMaxTurns          = 2
	narrationMaxTokens         = 1024
	narrationInputBudgetTokens = 16000
	narrationTurnTimeout       = 20 * time.Second
	narrationBatchTimeout      = 45 * time.Second
	narrationBatchLimit        = 3
	maxNarrativeRunes          = 1200
	maxDeterministicLinks      = 4
)

// Narration is a deterministic summary or a validated model interpretation.
type Narration struct {
	Text           string   `json:"text"`
	Source         string   `json:"source"`
	Citations      []string `json:"citations"`
	FallbackReason string   `json:"-"`
	llmAttempted   bool
}

// DeterministicNarration summarizes an incident from its root cause and
// first evidence links. It never calls the LLM.
func DeterministicNarration(inc Incident) Narration {
	var b strings.Builder
	root := inc.RootCause
	if root == "" {
		root = "Incident detected"
	}
	b.WriteString(root)
	for i, l := range inc.CausalChain {
		if i == maxDeterministicLinks {
			break
		}
		fmt.Fprintf(&b, "; E%d: %s", i+1, linkText(l))
	}
	return Narration{Text: truncateRunes(b.String(), 2*maxNarrativeRunes),
		Source: NarrationDeterministic}
}

func (n Narration) fallback(reason string) Narration {
	n.Source = NarrationDeterministic
	n.FallbackReason = reason
	n.Citations = nil
	return n
}

func linkText(l ChainLink) string {
	if l.Evidence == "" {
		return l.Description
	}
	return l.Description + " (" + l.Evidence + ")"
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "..."
}

// narrate returns the LLM narration of inc, or the deterministic one with
// the reason the LLM was not used. It never holds e.mu during I/O.
func (e *Engine) narrate(ctx context.Context, inc Incident) Narration {
	ev := e.gatherEvidence(ctx, inc)
	det := deterministicNarration(inc, ev)
	e.mu.Lock()
	client, enabled := e.llmClient, e.cfg.NarrationEnabled
	e.mu.Unlock()
	if !enabled {
		return det.fallback("narration disabled")
	}
	if client == nil || !client.IsEnabled() {
		return det.fallback("llm unavailable")
	}
	det.llmAttempted = true
	n, err := runNarration(ctx, client, inc, ev)
	if err != nil {
		if !client.IsEnabled() {
			return det.fallback("llm unavailable (disabled during narration)")
		}
		return det.fallback(narrationFailure(err))
	}
	n.llmAttempted = true
	return n
}

var (
	errNarrationBudget    = errors.New("input budget exceeded")
	errNarrationTurnLimit = errors.New("tool turn limit reached")
)

func narrationFailure(err error) string {
	switch {
	case errors.Is(err, llm.ErrRateLimited):
		return "llm rate limited"
	case errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, context.Canceled):
		return "llm timeout"
	case errors.Is(err, llm.ErrEmptyResponse):
		return "llm empty response"
	case errors.Is(err, llm.ErrMalformedToolCall):
		return "llm malformed tool call"
	default:
		return truncateRunes(err.Error(), 200)
	}
}

// runNarration drives at most narrationMaxTurns tool-calling turns. The
// last turn forbids tools; tool calls there end the narration.
func runNarration(
	ctx context.Context, client *llm.Client, inc Incident, probeEv incidentEvidence,
) (Narration, error) {
	ev := newEvidenceSet(inc, probeEv)
	msgs := narrationPrompt(inc, ev)
	for turn := 1; turn <= narrationMaxTurns; turn++ {
		if estimateMessageTokens(msgs) > narrationInputBudgetTokens {
			return Narration{}, errNarrationBudget
		}
		choice := llm.ToolChoiceAuto
		if turn == narrationMaxTurns {
			choice = llm.ToolChoiceNone
		}
		pctx := llm.WithPurpose(ctx, "rca_narration") // llm-04: usage ledger label
		res, err := client.ChatWithTools(pctx, msgs, narrationTools,
			llm.ToolOptions{MaxTokens: narrationMaxTokens,
				Timeout: narrationTurnTimeout, ToolChoice: choice})
		if err != nil {
			return Narration{}, err
		}
		if len(res.ToolCalls) == 0 {
			return parseNarration(res.Content, ev)
		}
		msgs = append(msgs, llm.Message{Role: "assistant",
			Content: res.Content, ToolCalls: res.ToolCalls})
		for _, call := range res.ToolCalls {
			msgs = append(msgs, llm.Message{Role: "tool",
				ToolCallID: call.ID, Content: ev.run(call)})
		}
	}
	return Narration{}, errNarrationTurnLimit
}

func estimateMessageTokens(msgs []llm.Message) int {
	n := 0
	for _, m := range msgs {
		n += len(m.Content)
		for _, c := range m.ToolCalls {
			n += len(c.Arguments)
		}
	}
	return n / 4
}

// parseNarration accepts only a complete JSON object (fences allowed, no
// truncation repair): {"claims": [{"text", "evidence_ids"}]}, or the M0
// form {"summary", "evidence_ids"} as a single claim. Every claim must
// cite known evidence (E#, P#, H#), and every number in a claim must
// appear in the evidence that claim cites (sre.ValidateClaims).
func parseNarration(content string, ev evidenceSet) (Narration, error) {
	var out struct {
		Claims      []sre.Claim `json:"claims"`
		Summary     string      `json:"summary"`
		EvidenceIDs []string    `json:"evidence_ids"`
	}
	cleaned := llm.StripJSON(content, llm.JSONObject)
	if err := json.Unmarshal([]byte(cleaned), &out); err != nil {
		return Narration{}, errors.New("malformed narration JSON")
	}
	claims := out.Claims
	if claims == nil {
		summary := strings.TrimSpace(out.Summary)
		if summary == "" {
			return Narration{}, errors.New("invalid summary: empty")
		}
		if utf8.RuneCountInString(summary) > maxNarrativeRunes {
			return Narration{}, fmt.Errorf("invalid summary: longer than %d "+
				"characters", maxNarrativeRunes)
		}
		claims = []sre.Claim{{Text: summary, EvidenceIDs: out.EvidenceIDs}}
	}
	if err := sre.ValidateClaims(claims, ev.catalog()); err != nil {
		return Narration{}, err
	}
	texts := make([]string, len(claims))
	for i, c := range claims {
		// ValidateClaims already checked each number against this claim's citations.
		text, bad := prose.Check(c.Text, prose.Allowed{OpenIssues: 1, Numbers: prose.Numbers(c.Text)})
		if len(bad) > 0 || text == "" {
			return Narration{}, errors.New("unsupported incident explanation")
		}
		texts[i] = text
	}
	text := strings.Join(texts, " ")
	if utf8.RuneCountInString(text) > maxNarrativeRunes {
		return Narration{}, fmt.Errorf("invalid summary: longer than %d "+
			"characters", maxNarrativeRunes)
	}
	return Narration{Text: text, Source: NarrationLLM,
		Citations: sre.Citations(claims)}, nil
}

// pendingEvent is a notification that became due, with the incident it
// describes (for narration).
type pendingEvent struct {
	event    notify.Event
	incident Incident
}

func narratedEvent(typ string) bool {
	return typ == "incident_detected" || typ == "incident_escalated"
}
