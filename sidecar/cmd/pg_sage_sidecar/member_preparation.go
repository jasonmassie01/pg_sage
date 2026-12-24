package main

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/databricksauth"
	"github.com/pg-sage/sidecar/internal/fleet"
)

func retryableStartup(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) ||
		errors.Is(err, databricksauth.ErrEndpointPermanent) {
		return false
	}
	var state *pgconn.PgError
	if errors.As(err, &state) {
		return strings.HasPrefix(state.Code, "08") ||
			state.Code == "57P03" || state.Code == "53300"
	}
	var network net.Error
	var connection *pgconn.ConnectError
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) ||
		errors.As(err, &connection)
}

var preparingMembers sync.WaitGroup

// Keep startup responsive during a bootstrap or remote outage. Only the
// placeholder registered for this generation can be replaced. Reconfiguration
// or removal wins even when it races with a successful preparation.
func startMemberPreparation(ctx context.Context, b *fleetBootstrap, dbs []config.DatabaseConfig) {
	slots := make(chan struct{}, 4)
	for _, db := range dbs {
		old := fleetMgr.GetInstance(db.Name)
		if old == nil || old.Pool != nil {
			continue
		}
		preparingMembers.Add(1)
		go func() {
			defer preparingMembers.Done()
			for fleetMgr.GetInstance(db.Name) == old {
				select {
				case <-ctx.Done():
					return
				case slots <- struct{}{}:
				}
				err := prepareOneMember(ctx, b, db, old)
				<-slots
				if err == nil || ctx.Err() != nil {
					return
				}
				old.UpdateStatus(func(s *fleet.InstanceStatus) {
					s.Error = "Could not prepare this database. Retrying in 30 seconds."
				})
				if waitForRetry(ctx, 30*time.Second) != nil {
					return
				}
			}
		}()
	}
}

func prepareOneMember(ctx context.Context, b *fleetBootstrap, db config.DatabaseConfig,
	old *fleet.DatabaseInstance) error {
	if ctx.Err() != nil || fleetMgr.GetInstance(db.Name) != old {
		return nil
	}
	rt, err := prepareFleetRuntimeContext(ctx, db, b.controlPool, openFleetPool)
	if err != nil {
		return err
	}
	rt.inst.DatabaseID = old.DatabaseID
	err = fleetMgr.ReplaceInstanceIfCurrent(ctx, db.Name, old, rt.inst, healthCheckStoreDatabase)
	if err != nil {
		return err
	}
	updateInstanceFindings(ctx, rt.inst)
	return nil
}
