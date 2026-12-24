package modelpass

import (
	"errors"

	"github.com/pg-sage/sidecar/internal/llm"
)

// A recorder is private to one sequential sample. The transport checks
// the serialized prompt and its full wire cap before every request. All
// samples already have separate shares of the investigation's reservation.
func (r *recorder) CanSpend(tokens int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return tokens >= 0 && int64(tokens) <= int64(r.limit)-r.spent
}

func (r *recorder) Spend(tokens int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spent += int64(tokens)
}

var errRevisionChanged = errors.New("review provider revision changed during sampling")

// Account for billed malformed replies before handling the error. A provider
// may also identify its resolved alias and backend on a refused tool turn.
// The recorder's lock is held by the caller.
func (r *recorder) charge(res llm.ToolResult, err error) error {
	r.usage.prompt += int64(max(0, res.PromptTokens))
	r.usage.completion += int64(max(0, res.CompletionTokens))
	r.usage.reasoning += int64(max(0, res.ReasoningTokens))
	if r.spent > int64(r.limit) {
		return llm.ErrBudgetExhausted
	}
	if err == nil || res.Tokens > 0 || res.RevisionHash != "" {
		if r.responded && r.revision != res.RevisionHash {
			return errRevisionChanged
		}
		r.revision, r.responded = res.RevisionHash, true
	}
	return err
}

// Do not combine successful samples from two backend revisions, including
// a provider that drops the revision metadata partway through the pass.
func consistentRevisions(runs []runOutcome) bool {
	var seen bool
	var revision string
	for _, r := range runs {
		if r.status != StatusDone {
			continue
		}
		if seen && revision != r.revision {
			return false
		}
		seen, revision = true, r.revision
	}
	return true
}
