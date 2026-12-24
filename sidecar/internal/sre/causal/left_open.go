package causal

import "fmt"

func scoreLeftOpen(s connSample) (Hypothesis, bool) {
	if len(s.groups) == 0 {
		return Hypothesis{}, false
	}
	opened := map[string]int64{}
	for _, g := range s.groups {
		if !g.InCurrentDatabase || g.Application == "" || g.Backends <= 0 {
			continue
		}
		switch g.State {
		case "idle in transaction", "idle in transaction (aborted)":
			opened[g.Application] += g.Backends
		}
	}
	var app string
	var n int64
	for name, count := range opened {
		if count > n || count == n && name < app {
			app, n = name, count
		}
	}
	total := s.groups[0].TotalClientBackends
	if n < 3 || total < n || n <= total/2 {
		return Hypothesis{}, false
	}
	h := newHypothesis(LeftOpen, appSubject(app))
	h.add(.95, s.ev, fmt.Sprintf("%q holds %d of %d connections in open transactions",
		app, n, total))
	return h, true
}
