package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

func (r *cadenceReload) controlPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	notifyDispatchersMu.Lock()
	defer notifyDispatchersMu.Unlock()
	for pool, d := range notifyDispatchers {
		if d == r.dispatcher {
			return pool
		}
	}
	t.Fatal("missing shared control pool")
	return nil
}

func changeCadence(ctx context.Context, seconds int) error {
	desired := configController.Desired()
	desired.Config.Databases[0].AnalyzerIntervalSeconds = seconds
	result, err := configController.Apply(ctx, desired.Generation, desired.Config)
	if err != nil || result.ComponentStatus[config.FleetDatabasesOwner] != "applied" {
		return fmt.Errorf("apply %ds cadence: %v %v", seconds, result.ComponentStatus, err)
	}
	return nil
}

func activeCadence(t *testing.T, seconds int) *fleet.DatabaseInstance {
	t.Helper()
	active := configController.Active().Config.Databases[0]
	member := fleetMgr.GetInstance("orders")
	if member == nil || member.Analyzer == nil || poolClosed(member.Pool) ||
		active.AnalyzerIntervalSeconds != seconds || member.Config.AnalyzerIntervalSeconds != seconds {
		t.Fatalf("expected a published orders member with %ds cadence", seconds)
	}
	eventually(t, 30*time.Second, "member's initial review", func() bool {
		return !member.Analyzer.LastSuccess().IsZero()
	})
	return member
}

// The startup check and provider probe both precede binding. Let a real
// reload replace the instance at that point, before resuming the older build.
func (r *cadenceReload) buildMember(t *testing.T, startup, overlap bool) error {
	t.Helper()
	control := r.controlPool(t)
	old := r.old
	if startup {
		old = &fleet.DatabaseInstance{Name: old.Name, Config: old.Config,
			DatabaseID: old.DatabaseID, Status: &fleet.InstanceStatus{}}
		fleetMgr.RegisterInstance(old)
		if err := fleet.ShutdownInstance(t.Context(), r.old); err != nil {
			t.Fatal(err)
		}
	}
	if overlap {
		var first atomic.Bool
		probe := detectRuntimeProvider
		detectRuntimeProvider = func(ctx context.Context, p *pgxpool.Pool) (string, error) {
			if first.CompareAndSwap(false, true) {
				if err := changeCadence(t.Context(), 120); err != nil {
					t.Fatal(err)
				}
			}
			return probe(ctx, p)
		}
		t.Cleanup(func() { detectRuntimeProvider = probe })
	}
	if startup {
		b := &fleetBootstrap{controlName: "ctl", controlPool: control}
		return prepareOneMember(t.Context(), b, old.Config, old)
	}
	rt := &databaseRuntime{inst: old, spec: databaseRuntimeSpec{
		Scope: "fleet", Name: old.Name, Config: old.Config, Pool: old.Pool,
		ControlPool: control, Parent: t.Context(),
	}}
	return rt.rebuildForProvider("self-managed")
}

func TestSubscriptionCadenceHandoffConstruction(t *testing.T) {
	for _, entry := range []string{"startup", "reprobe"} {
		for _, outcome := range []string{"published", "superseded"} {
			t.Run(entry+"/"+outcome, func(t *testing.T) {
				r := newCadenceReload(t, false)
				overlap := outcome == "superseded"
				err := r.buildMember(t, entry == "startup", overlap)
				seconds := 30
				if overlap {
					if !errors.Is(err, fleet.ErrInstanceConflict) {
						t.Fatalf("older build must lose to the published member: %v", err)
					}
					seconds = 120
				} else if err != nil {
					t.Fatalf("publish replacement: %v", err)
				}
				activeCadence(t, seconds)
				r.insertObservation(t)
				r.renew(t)
				r.submit(t)
				r.checkRoute(t, "sent", 1)
				r.clock.advance = 31 * time.Second
				r.checkRoute(t, "sent", 1)
			})
		}
	}
}

// Do not substitute a timer for a retiring generation. Park an actual
// executor action and signal when its normal quiesce function is entered.
func parkCadenceAction(t *testing.T, old *fleet.DatabaseInstance) (
	<-chan struct{}, func(),
) {
	t.Helper()
	actionCtx := runtimeBoundContext(t, old)
	started, proceed, draining := make(chan struct{}), make(chan struct{}), make(chan struct{})
	quiesce := old.Quiesce
	old.Quiesce = func(ctx context.Context) (func(), error) {
		close(draining)
		return quiesce(ctx)
	}
	var finished atomic.Bool
	done := make(chan error, 1)
	go func() {
		_, err := old.Executor.Apply(actionCtx, gatedAction(old, started, proceed, &finished))
		done <- err
	}()
	release := sync.OnceFunc(func() {
		close(proceed)
		if err := <-done; err != nil || !finished.Load() {
			t.Errorf("published change interrupted the retiring action: %v", err)
		}
	})
	t.Cleanup(release)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("action did not start")
	}
	return draining, release
}

func (r *cadenceReload) checkHeldDuringDrain(t *testing.T) {
	t.Helper()
	r.insertObservation(t)
	r.submit(t)
	r.checkRoute(t, "pending", 0)
	select {
	case <-time.After(6 * time.Second):
	case <-t.Context().Done():
		t.Fatal("interrupted during action drain")
	}
	const q = `SELECT count(*),count(*) FILTER
        (WHERE status='deferred' AND channel='subscription_check')
        FROM sage.alert_log WHERE finding_id=$1`
	var decisions, held int
	err := r.db.QueryRow(t.Context(), q, r.id).Scan(&decisions, &held)
	if err != nil || decisions != 1 || held != 1 || r.calls.Load() != 0 {
		t.Errorf("during drain: %d decisions, %d held, %d calls, err=%v",
			decisions, held, r.calls.Load(), err)
	}
}

func TestSubscriptionCadenceHandoffActionDrain(t *testing.T) {
	for _, mode := range []string{"wait", "cancel_apply"} {
		t.Run(mode, func(t *testing.T) {
			r := newCadenceReload(t, true)
			if err := changeCadence(t.Context(), 120); err != nil {
				t.Fatal(err)
			}
			old := activeCadence(t, 120)
			draining, release := parkCadenceAction(t, old)
			defer release()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			applied := make(chan error, 1)
			go func() { applied <- changeCadence(ctx, 30) }()
			select {
			case <-draining:
			case err := <-applied:
				t.Fatalf("apply returned before action drain: %v", err)
			case <-time.After(30 * time.Second):
				t.Fatal("action drain never began")
			}
			if mode == "cancel_apply" {
				cancel()
			}
			activeCadence(t, 30)
			r.checkHeldDuringDrain(t)
			release()
			if err := <-applied; err != nil {
				t.Fatal(err)
			}
			if err := fleet.ShutdownInstance(t.Context(), old); err != nil {
				t.Fatal(err)
			}
			r.renew(t)
			r.clock.advance = 31 * time.Second
			r.checkRoute(t, "sent", 1)
			r.awaitLog(t, r.id, "sent", "webhook:local", true)
			if got := r.calls.Load(); got != 1 {
				t.Fatalf("wanted one fresh legacy opening, got %d", got)
			}
		})
	}
}

type cadenceRefusal struct {
	failingCommit
	refuse func() error
}

func (cadenceRefusal) Name() string { return config.BriefingOwner }

func (o cadenceRefusal) Prepare(context.Context, config.ConfigSnapshot, config.ConfigSnapshot) (
	config.PreparedReconfiguration, error,
) {
	return o, nil
}

func (o cadenceRefusal) Commit(context.Context) error { return o.refuse() }

// Finish the previous drain while a second reload has made a reversible
// publication. Its subsequent rejection must leave the first owner intact.
func TestSubscriptionCadenceHandoffOverlap(t *testing.T) {
	r := newCadenceReload(t, true)
	draining, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	r.old.Quiesce = func(ctx context.Context) (func(), error) {
		close(draining)
		select {
		case <-proceed:
			return func() {}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	applied := make(chan error, 1)
	go func() { applied <- changeCadence(t.Context(), 120) }()
	select {
	case <-draining:
	case err := <-applied:
		t.Fatalf("apply returned before drain: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("first generation did not start draining")
	}
	accepted := activeCadence(t, 120)
	refuseNextCadence(t, accepted, func() {
		release()
		select {
		case err := <-applied:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(20 * time.Second):
			t.Error("first drain failed to finish")
		}
	})
	r.insertObservation(t)
	r.submit(t)
	r.checkRoute(t, "sent", 1)
	r.awaitLog(t, r.id, "sent", "webhook:local", true)
	if got := r.calls.Load(); got != 1 {
		t.Errorf("wanted one opening from the restored owner, got %d", got)
	}
}

func refuseNextCadence(t *testing.T, accepted *fleet.DatabaseInstance, duringCommit func()) {
	t.Helper()
	reached := false
	later := cadenceRefusal{refuse: func() error {
		reached = true
		if fleetMgr.GetInstance("orders") == accepted ||
			configController.Active().Config.Databases[0].AnalyzerIntervalSeconds != 120 {
			t.Error("second change must still be reversible during refusal")
		}
		duringCommit()
		return errors.New("refuse second interval")
	}}
	if err := configController.RegisterOwner(later); err != nil {
		t.Fatal(err)
	}
	desired := configController.Desired()
	desired.Config.Databases[0].AnalyzerIntervalSeconds = 30
	desired.Config.Briefing.OnlyWhenChanged = !desired.Config.Briefing.OnlyWhenChanged
	result, err := configController.Apply(t.Context(), desired.Generation, desired.Config)
	if err != nil || result.ComponentStatus[config.FleetDatabasesOwner] != "commit_failed" ||
		!reached || activeCadence(t, 120) != accepted {
		t.Fatalf("refusal failed to restore accepted member: %v %v", result.ComponentStatus, err)
	}
}
