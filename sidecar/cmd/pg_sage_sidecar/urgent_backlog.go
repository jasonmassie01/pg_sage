package main

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/rca"
)

// Share the urgent watcher lifecycle, including its sleeping-provider exclusions.
// Only the cluster owner reads slot progress and current capacity.
func (rt *databaseRuntime) watchBacklog() {
	var watch rca.BacklogWatch
	tick := time.NewTicker(rca.BacklogInterval)
	defer tick.Stop()
	var failed bool
	for {
		select {
		case <-rt.ctx.Done():
			return
		case <-tick.C:
			if !currentFleetLeader().IsLeader() {
				watch = rca.BacklogWatch{}
				continue
			}
			owner := rt.rca.ClusterOwner()
			watch.Config = rt.cfg
			if rt.collector != nil {
				watch.Snapshot = rt.collector.LatestSnapshot()
			}
			query, slot, err := watch.Check(rt.ctx, rt.spec.Pool, owner)
			if rt.ctx.Err() != nil {
				return
			}
			if err != nil && !failed {
				logWarn("reach", "Query and slot progress unavailable. Retrying the catalog read.")
			}
			failed = err != nil
			if owner && rt.rca.ClusterOwner() && currentFleetLeader().IsLeader() {
				ctx, cancel := context.WithTimeout(rt.ctx, 2*time.Second)
				slot.Capacity.At = time.Now().UTC()
				slot.Capacity.Pressure = rt.collector.CurrentPressure(ctx)
				cancel()
			}
			if !currentFleetLeader().IsLeader() {
				continue
			}
			ctx, cancel := context.WithTimeout(rt.ctx, 3*time.Second)
			err = rt.rca.RecordBacklog(ctx, rt.spec.Pool, query, slot, owner)
			cancel()
			if err != nil && rt.ctx.Err() == nil {
				logWarn("reach", "Could not record query, slot or capacity observations. Retrying.")
			}
		}
	}
}
