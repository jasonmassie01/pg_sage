package modelpass

import "github.com/pg-sage/sidecar/internal/agentloop"

const subsetNotice = "\nOnly a subset of the pack is seeded. A missing alias does not imply " +
	"a missing observation. Cite only evidence you actually received."

// Preserve the candidate prefix and reserve room for a read and a final answer.
// If even the prefix exceeds budget, leave admission to the normal loop guard.
// Never truncate a fact, change its digest or mutate a seed shared by parallel runs.
func (p *pass) limitEvidence(cfg agentloop.Config) agentloop.Config {
	n := len(p.in.Candidates)
	if len(cfg.Seed) <= n {
		return cfg
	}
	limit := cfg.Budget.MaxTokens
	if cfg.Budget.MaxSteps > 1 && cfg.Budget.MaxCalls > 0 {
		limit /= 2
	}
	base := cfg
	base.Seed = cfg.Seed[:n:n]
	base.Task += subsetNotice

	// Three bytes per spare token leaves room for escaping, labels and framing.
	// Count the alias and brackets per record, then verify the rendered request.
	room := 3*(limit-base.OpeningTokens()) - 128
	priority := make(map[string]bool)
	for _, c := range p.in.Candidates {
		for _, id := range c.EvidenceIDs {
			priority[p.ren.hideID(id)] = true
		}
	}
	chosen := make(map[string]bool)
	for _, linked := range []bool{true, false} {
		for _, e := range cfg.Seed[n:] {
			cost := len(e.Text) + len(e.Label) + 24
			if priority[e.ID] == linked && cost <= room {
				chosen[e.ID] = true
				room -= cost
			}
		}
	}
	for _, e := range cfg.Seed[n:] {
		if chosen[e.ID] {
			base.Seed = append(base.Seed, e)
		}
	}
	if len(base.Seed) == len(cfg.Seed) {
		base.Task = cfg.Task
	}
	if base.OpeningTokens() > limit {
		base.Seed = base.Seed[:n:n]
		// Never make an otherwise affordable candidate-only call fail due to the notice.
		if base.OpeningTokens() > base.Budget.MaxTokens {
			base.Task = cfg.Task
		}
	}
	return base
}
