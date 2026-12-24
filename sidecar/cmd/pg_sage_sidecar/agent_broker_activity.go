package main

import (
	"context"
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/agentguard/broker"
	"github.com/pg-sage/sidecar/internal/agentguard/envbind"
	"github.com/pg-sage/sidecar/internal/api"
)

// AgentActivityReport serves the partial fleet view. Authorize the principal
// once, then use the same binding resolver as the broker. Reading evidence
// requires no environment reconciliation or role changes.
func (agentActivityAPI) AgentActivityReport(ctx context.Context, req broker.ActivityRequest) (
	api.ActivityReport, error) {
	rt, err := processAgentBroker()
	if err != nil {
		return api.ActivityReport{}, err
	}
	if _, err := rt.store.Get(ctx, req.PrincipalID); err != nil {
		return api.ActivityReport{}, err
	}
	if fleetMgr == nil || agentEnvSvc == nil || agentEnvSvc.Resolve == nil {
		return api.ActivityReport{}, broker.ErrUnavailable
	}
	scan := activityScan{resolve: agentEnvSvc.Resolve, read: broker.ReadActivity}
	return scan.fleet(ctx, fleetNames(fleetMgr), req)
}

type activityScan struct {
	resolve envbind.Resolver
	read    func(context.Context, broker.Target, broker.ActivityRequest) (broker.Activity, error)
}

type activityResult struct {
	data broker.Activity
	gap  string
}

// Bound the fan-out even on a large fleet. Readers own distinct positions.
// Reserve time in the HTTP deadline to return the results that arrived.
func (s activityScan) fleet(ctx context.Context, names []string, req broker.ActivityRequest) (
	api.ActivityReport, error) {
	budget, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	results := make([]activityResult, len(names))
	jobs := make(chan int, len(names))
	for i := range names {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(len(names), 4) {
		wg.Go(func() {
			for i := range jobs {
				results[i] = s.one(budget, names[i], req)
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return api.ActivityReport{}, err
	}
	var report api.ActivityReport
	for i, result := range results {
		if result.gap == "" {
			report.Items = append(report.Items, result.data)
			continue
		}
		gap := api.ActivityGap{Database: names[i], Reason: result.gap}
		report.Gaps = append(report.Gaps, gap)
	}
	return report, nil
}

func (s activityScan) one(parent context.Context, name string,
	req broker.ActivityRequest) activityResult {
	unavailable := activityResult{gap: "unavailable"}
	if parent.Err() != nil {
		return unavailable
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	db, err := s.resolve(ctx, name)
	if err != nil || db.Name != name || db.Pool == nil {
		return unavailable
	}
	if db.ID == "" {
		return activityResult{gap: "unbound"}
	}
	t := broker.Target{Name: name, Pool: db.Pool, DatabaseID: db.ID}
	data, err := s.read(ctx, t, req)
	if err != nil || data.Database != name {
		return unavailable
	}
	now, err := s.resolve(ctx, name)
	if err != nil || now.Name != name || now.ID != db.ID || now.Pool != db.Pool {
		return unavailable
	}
	return activityResult{data: data}
}
