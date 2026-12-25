package agentguard

import (
	"context"
	"fmt"
)

// Every target owns its executor. The fleet stop must never latch an executor
// that also serves human changes and scheduled maintenance.
type agentCanceler interface {
	CancelFor(context.Context, string) (int, error)
}

func interruptAgents(ctx context.Context, targets []KillTarget, k killScope, rep *KillReport) {
	principal := "*"
	if k.scope == KillScopePrincipal {
		principal = k.ids[0]
	}
	type result struct {
		count int
		err   error
	}
	results := make(chan result, len(targets))
	n := 0
	for _, t := range targets {
		if stop, ok := t.Executor.(agentCanceler); ok {
			n++
			go func() {
				count, err := stop.CancelFor(ctx, principal)
				if err != nil {
					err = fmt.Errorf("confirm stopped agent work on %s: %w", t.Name, err)
				}
				results <- result{count, err}
			}()
		}
	}
	for range n {
		r := <-results
		rep.RunsEnded += r.count
		rep.ControlError = joinErr(rep.ControlError, r.err)
		if r.err != nil {
			rep.RunsUnconfirmed = true
		}
	}
}
