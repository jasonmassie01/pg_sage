package main

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
)

// An incident alone cannot authorize a session action. Persist the findings
// through the normal suppression, recommendation and clearance lifecycle.
// A new wait only arms the shared ticker. Publish the measured graph once
// unless we waited for a cycle or a newer observation replaced the sample.
func (a *rcaAdapter) probeSessionActions(ctx context.Context,
	cfg *config.Config) ([]analyzer.Finding, error) {
	before, hadAlert := a.lockObs.Sample()
	findings, err := analyzer.ProbeLockChains(ctx, a.pool, cfg, a.lockObs)
	if err != nil || a.lockPublisher == nil || len(findings) == 0 && !hadAlert {
		return findings, err
	}
	ready := time.Now()
	publish := func(ctx context.Context) (analyzer.OutOfCycle, bool, error) {
		if current, _ := a.lockObs.Sample(); current != before+1 || time.Since(ready) > time.Second {
			fresh, probeErr := analyzer.ProbeLockChains(ctx, a.pool, cfg, a.lockObs)
			if probeErr != nil {
				return analyzer.OutOfCycle{}, false, probeErr
			}
			findings = fresh
		}
		run := analyzer.OutOfCycle{Findings: findings, Evaluated: []string{"lock_chain"}}
		return run, true, nil
	}
	err = a.lockPublisher.RunOutOfCycle(ctx, publish)
	if err != nil {
		a.logFn("WARN", "publish session review: %v", err)
	}
	return findings, nil
}
