package analyzer

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/llm"
)

// LLMPlanNarrator generates a plain-English "why did the plan change"
// narrative for plan_regression findings (C6). This is an LLM-native
// differentiator: nobody explains plan flips well, and the narrative
// drives the operator to the right fix.
type LLMPlanNarrator struct {
	client *llm.Client
	logFn  func(string, string, ...any)
}

// NewLLMPlanNarrator builds a narrator over an LLM client.
func NewLLMPlanNarrator(
	client *llm.Client, logFn func(string, string, ...any),
) *LLMPlanNarrator {
	return &LLMPlanNarrator{client: client, logFn: logFn}
}

const planNarrativeSystem = `You are a PostgreSQL performance expert. A query's ` +
	`plan or runtime changed. Keep estimates distinct from timings. Explain ` +
	`the observed difference and the single best next check. Label possible causes as ` +
	`uncertain. Do not infer a plan change or measured slowdown without evidence. ` +
	`No markdown. Output only the explanation. ` + llm.UntrustedDataRule

// Narrate enriches each plan_regression finding with an LLM narrative in
// Detail["narrative"]. Model output never replaces the deterministic
// Recommendation. No-op when the client is nil/disabled.
func (n *LLMPlanNarrator) Narrate(ctx context.Context, findings []Finding) []Finding {
	if n == nil || n.client == nil || !n.client.IsEnabled() {
		return findings
	}
	for i := range findings {
		if findings[i].Category != "plan_regression" {
			continue
		}
		nctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		pctx := llm.WithPurpose(nctx, "plan_narrative") // llm-04: usage ledger label
		narrative, _, err := n.client.Chat(
			pctx, planNarrativeSystem,
			buildPlanNarrativePrompt(findings[i]), 512)
		cancel()
		if err != nil {
			if n.logFn != nil {
				n.logFn("WARN", "plan narrative failed: %v", err)
			}
			continue
		}
		// json_mode wraps prose in a JSON object; store plain text (C6).
		narrative = strings.TrimSpace(llm.UnwrapText(narrative))
		if narrative == "" {
			continue
		}
		if findings[i].Detail == nil {
			findings[i].Detail = map[string]any{}
		}
		findings[i].Detail["narrative"] = narrative
	}
	return findings
}

// buildPlanNarrativePrompt assembles the evidence for one regression.
// Query text, node changes and plan summaries are database content: they
// are delimited as untrusted data with literals and comments redacted.
// Pure and testable.
func buildPlanNarrativePrompt(f Finding) string {
	d := f.Detail
	var b strings.Builder
	fmt.Fprintf(&b, "Query:\n%s\n", llm.SanitizePromptSQL("query", planDetailStr(d, "query")))
	if ratio := planDetailFloat(d, "time_ratio"); ratio > 0 {
		fmt.Fprintf(&b, "Execution took %.1fx as long (%.3f ms to %.3f ms)\n",
			ratio, planDetailFloat(d, "previous_ms"), planDetailFloat(d, "current_ms"))
	}
	if ratio := planDetailFloat(d, "cost_ratio"); ratio > 0 {
		fmt.Fprintf(&b, "Estimated cost ratio: %.1fx (from %.0f to %.0f)\n",
			ratio, planDetailFloat(d, "previous_cost"), planDetailFloat(d, "current_cost"))
	}
	if changed, ok := d["plan_changed"].(bool); !ok {
		b.WriteString("Whether the plan shape changed is unknown.\n")
	} else if !changed {
		b.WriteString("Plan shape stayed the same.\n")
	}
	if change := planDetailStr(d, "execution_change"); change != "" {
		fmt.Fprintf(&b, "Execution evidence:\n%s\n", llm.SanitizePromptSQL("execution_change", change))
	}
	if nc := planDetailStrings(d, "node_changes"); len(nc) > 0 {
		fmt.Fprintf(&b, "Plan node changes:\n%s\n",
			llm.SanitizePromptSQL("node_changes", strings.Join(nc, "; ")))
	}
	if spills, _ := d["new_disk_spills"].(bool); spills {
		b.WriteString("New disk spills appeared in the plan.\n")
	}
	if s := planDetailStr(d, "previous_summary"); s != "" {
		fmt.Fprintf(&b, "Previous plan:\n%s\n", llm.SanitizePromptSQL("previous_plan", s))
	}
	if s := planDetailStr(d, "current_summary"); s != "" {
		fmt.Fprintf(&b, "Current plan:\n%s\n", llm.SanitizePromptSQL("current_plan", s))
	}
	return b.String()
}

func planDetailStr(d map[string]any, k string) string {
	if d == nil {
		return ""
	}
	s, _ := d[k].(string)
	return s
}

func planDetailFloat(d map[string]any, k string) float64 {
	if d == nil {
		return 0
	}
	switch v := d[k].(type) {
	case float64:
		return v
	case int64:
		return float64(v)
	case int:
		return float64(v)
	}
	return 0
}

func planDetailStrings(d map[string]any, k string) []string {
	if d == nil {
		return nil
	}
	switch v := d[k].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
