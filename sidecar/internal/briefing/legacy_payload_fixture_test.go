package briefing

import (
	"encoding/json"
	"fmt"
	"github.com/pg-sage/sidecar/internal/llm"
)

// promptJSON is the payload as the LLM sees it: without case keys.
func (p Payload) promptJSON() (string, error) {
	view := p
	view.Digest = nil
	view.Findings = make([]FindingRef, len(p.Findings))
	for i, f := range p.Findings {
		f.CaseKey = ""
		view.Findings[i] = f
	}
	b, err := json.Marshal(view)
	if err != nil {
		return "", fmt.Errorf("encode briefing payload: %w", err)
	}
	return string(b), nil
}

// byID indexes the payload's findings by id.
func (p Payload) byID() map[int64]FindingRef {
	out := make(map[int64]FindingRef, len(p.Findings))
	for _, f := range p.Findings {
		out[f.ID] = f
	}
	return out
}

// allowedStatements is every recommended statement, raw and redacted, in
// normalized form.
func (p Payload) allowedStatements() map[string]bool {
	out := make(map[string]bool)
	for _, f := range p.Findings {
		for _, sql := range []string{f.rawSQL, f.RecommendedSQL} {
			for _, piece := range llm.SplitStatements(sql) {
				if n := normalizeStatement(piece); n != "" {
					out[n] = true
				}
			}
		}
	}
	return out
}
