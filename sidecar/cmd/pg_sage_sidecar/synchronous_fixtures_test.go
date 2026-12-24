package main

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
	"log"
	"time"
)

// Synchronous fixtures can install generations directly. The daemon only
// installs through the shutdown-scoped preparation supervisor.
// registerStoreDatabase connects to a database from a store
// record and registers it with the fleet manager.
func registerStoreDatabase(
	state *metaDBState, rec store.DatabaseRecord,
) {
	if config.ValidateDatabaseName(rec.Name) != nil {
		log.Printf("registration %d offline: repair its database alias in Fleet", rec.ID)
		return
	}
	inst, err := prepareStoreDatabase(
		context.Background(), state, rec,
	)
	if err != nil {
		logStorePrepareFailure(rec.Name, err)
		registerFailedInstance(rec, err.Error())
		return
	}
	activateStoreDatabase(inst)
}

// registerFailedInstance adds a non-connected instance to the
// fleet for visibility in the dashboard.
func registerFailedInstance(rec store.DatabaseRecord, errMsg string) {
	fleetMgr.RegisterInstance(failedStoreInstance(rec, errMsg))
}

func activateStoreDatabase(inst *fleet.DatabaseInstance) {
	activateStoreDatabaseWithManager(fleetMgr, inst)
}

func activateStoreDatabaseWithManager(
	mgr *fleet.DatabaseManager, inst *fleet.DatabaseInstance,
) {
	mgr.RegisterInstance(inst)
	updateInstanceFindings(context.Background(), inst)
	logInfo("meta-db", "db %q: initialized", inst.Name)
}

// checkPoolHealth pings p under a 5 s bound, records the result in
// poolHealth and warns on a failed ping or an exhausted pool.
func checkPoolHealth(parent context.Context, p *pgxpool.Pool) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	err := p.Ping(ctx)
	cancel()
	if errors.Is(parent.Err(), context.Canceled) {
		return // shutting down: not a health result
	}
	poolHealth.record(err == nil)
	if err != nil {
		logWarn("pool-health", "ping failed: %v", err)
	}
	stat := p.Stat()
	if stat.TotalConns() == stat.MaxConns() && stat.IdleConns() == 0 {
		logWarn("pool-health", "exhausted — total=%d max=%d",
			stat.TotalConns(), stat.MaxConns())
	}
}
