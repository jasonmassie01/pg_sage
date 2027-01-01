package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

// Exercise only the member lifecycle. The control pool and member pools
// belong to the test. No metadata store or connection setup is involved.
func TestSubscriptionCadenceMetaPublication(t *testing.T) {
	for _, mode := range []string{"discard", "rebuild", "reconnect"} {
		t.Run(mode, func(t *testing.T) {
			saved := globalMetaState
			t.Cleanup(func() { globalMetaState = saved })
			r := newCadenceReload(t, false)
			if err := fleetMgr.RemoveInstanceContext(t.Context(), "orders"); err != nil {
				t.Fatal(err)
			}
			globalMetaState = &metaDBState{Pool: r.controlPool(t)}
			rec := store.DatabaseRecord{ID: 1, Name: "orders"}
			initial := r.prepareMetaAlertMember(t, rec, nil)
			publishMetaAlertMember(t, initial)
			first := initial.candidate
			owner, ok := r.dispatcher.SubscriptionOwner(rec.Name, first.Pool)
			if !ok {
				t.Fatal("published member did not start its alert source")
			}
			change := r.prepareMetaAlertMember(t, rec, first)
			if _, ok := r.dispatcher.SubscriptionOwner(rec.Name, first.Pool); !ok {
				t.Error("unpublished replacement displaced the serving source")
			}
			winner := decideMetaAlertMember(t, change, mode)
			if (owner.Err() != nil) != (winner != first) {
				t.Error("source retirement did not follow acceptance")
			}
			if _, ok := r.dispatcher.SubscriptionOwner(rec.Name, winner.Pool); !ok ||
				fleetMgr.GetInstance(rec.Name) != winner {
				t.Error("installed member and serving source differ")
			}
			r.insertObservation(t)
			r.renew(t)
			r.submit(t)
			r.checkRoute(t, "sent", 1)
			r.clock.advance = 31 * time.Second
			r.checkRoute(t, "sent", 1)
		})
	}
}

func (r *cadenceReload) prepareMetaAlertMember(t *testing.T, rec store.DatabaseRecord,
	current *fleet.DatabaseInstance) *metaPlan {
	t.Helper()
	pool := cadenceMemberPool(t, r.db)
	inst, err := buildStoreDatabaseRuntime(t.Context(), rec, pool, nil)
	if err != nil {
		t.Fatalf("prepare owned runtime: %v", err)
	}
	t.Cleanup(func() {
		if err := fleet.ShutdownInstance(context.Background(), inst); err != nil {
			t.Errorf("retire owned runtime: %v", err)
		}
	})
	eventually(t, 30*time.Second, "prepared member review", func() bool {
		return !inst.Analyzer.LastSuccess().IsZero()
	})
	if _, ok := r.dispatcher.SubscriptionOwner(rec.Name, pool); ok {
		t.Error("prepared member claimed alert ownership before publication")
	}
	return &metaPlan{rec: rec, current: current, candidate: inst}
}

func publishMetaAlertMember(t *testing.T, p *metaPlan) {
	t.Helper()
	err := fleetMgr.WithLifecycle(t.Context(), func(op *fleet.LifecycleMutation) error {
		var out metaOutcome
		var err error
		if p.current == nil {
			out, err = p.publishAddition(op)
		} else {
			out, err = p.publishRebuild(op)
		}
		if err != nil {
			return err
		}
		if out.published != p.candidate || out.retired != p.current {
			return errors.New("wrong generation at publication")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("publish member: %v", err)
	}
}

func decideMetaAlertMember(t *testing.T, p *metaPlan, mode string) *fleet.DatabaseInstance {
	t.Helper()
	switch mode {
	case "discard":
		p.discard()
		if p.candidate != nil || poolClosed(p.current.Pool) {
			t.Fatal("discard affected the running generation")
		}
		return p.current
	case "rebuild":
		publishMetaAlertMember(t, p)
	case "reconnect":
		// Only exercise the install step used by reconnect. Both pool
		// identities are already known, so this performs no connection test.
		check := func(_ context.Context, inst *fleet.DatabaseInstance) error {
			if inst != p.candidate {
				return errors.New("unexpected install candidate")
			}
			return nil
		}
		err := fleetMgr.ReplaceInstanceIfCurrent(t.Context(), p.rec.Name, p.current, p.candidate, check)
		if err != nil {
			t.Fatalf("install reconnected generation: %v", err)
		}
	}
	return p.candidate
}
