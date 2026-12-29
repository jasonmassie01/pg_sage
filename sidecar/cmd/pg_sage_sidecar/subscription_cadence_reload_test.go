package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/alerting"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/startup"
)

// Advance only the lease selection clock after inspecting the queued
// decision. Neither the subscriber clock nor any evidence changes with it.
type cadenceRetryClock struct {
	*notify.MemoryStore
	advance time.Duration
}

func (c *cadenceRetryClock) ClaimDue(ctx context.Context, now time.Time, n int) (
	[]notify.OutboxEntry, error,
) {
	return c.MemoryStore.ClaimDue(ctx, now.Add(c.advance), n)
}

type cadenceReload struct {
	cadenceFixture
	clock      *cadenceRetryClock
	dispatcher *notify.Dispatcher
	old        *fleet.DatabaseInstance
	built      *databaseRuntime
	key        string
	id         int64
	calls      atomic.Int32
}

func newCadenceReload(t *testing.T, legacy bool) *cadenceReload {
	t.Helper()
	f := newCadenceFixture(t, 30)
	control := f.db
	f.db = bootstrapped(t, "cadence_member")
	r := &cadenceReload{cadenceFixture: f, clock: &cadenceRetryClock{MemoryStore: f.store}}
	r.dispatcher = sharedNotifyDispatcher(control)
	r.dispatcher.UseOutbox(r.clock)
	oldCtx, oldBuilt := shutdownCtx, runtimeBuilt
	shutdownCtx = t.Context()
	t.Cleanup(func() { shutdownCtx, runtimeBuilt = oldCtx, oldBuilt })
	analyzeSem = make(chan struct{}, 1)
	llmClient, llmMgr = nil, nil
	cfg.Mode, cfg.Trust.Level = "fleet", "observation"
	a := reloadDatabaseConfig(t, "orders", f.db.Config().ConnString())
	a.CollectorIntervalSeconds, a.AnalyzerIntervalSeconds = 30, 30
	b := reloadDatabaseConfig(t, "zaux", control.Config().ConnString())
	cfg.Databases = []config.DatabaseConfig{a, b}
	if legacy {
		r.captureLegacy(t)
	}
	fleetMgr = fleet.NewManager(cfg)
	initializeFleetBudget([]string{a.Name, b.Name})
	owner := &fleetDatabasesOwner{manager: func() *fleet.DatabaseManager { return fleetMgr },
		controlName: "ctl", controlPool: control}
	configController = config.NewConfigController(cfg, nil, &config.MonitorSettings{}, owner)
	r.old = r.register(t, a, control)
	fleetMgr.RegisterInstance(&fleet.DatabaseInstance{Name: b.Name, Config: b, DatabaseID: 2,
		Pool: cadenceMemberPool(t, control), Status: &fleet.InstanceStatus{Connected: true}})
	t.Cleanup(func() {
		drainAllInstances(t)
		if r.built != nil {
			if err := fleet.ShutdownInstance(context.Background(), r.built.inst); err != nil {
				t.Errorf("stop candidate: %v", err)
			}
		}
	})
	return r
}

func cadenceMemberPool(t *testing.T, p *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	member, err := pgxpool.NewWithConfig(t.Context(), p.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(member.Close)
	return member
}

// Start only the alert paths on the original member. The ordinary reload
// owner builds the replacement and tears it down on refusal.
func (r *cadenceReload) register(t *testing.T, db config.DatabaseConfig,
	control *pgxpool.Pool) *fleet.DatabaseInstance {
	t.Helper()
	spec := databaseRuntimeSpec{Scope: "fleet", Name: db.Name, Config: db, Parent: t.Context(),
		Pool: cadenceMemberPool(t, r.db), ControlPool: control}
	rt := newDatabaseRuntime(spec, &startup.CheckResult{PGVersionNum: detectPGVersion(r.db)})
	rt.startMonitorExtensions()
	old := &fleet.DatabaseInstance{Name: db.Name, Config: db, DatabaseID: 1, Pool: spec.Pool,
		Cancel: rt.cancel, Workers: rt.workers, Status: &fleet.InstanceStatus{Connected: true}}
	fleetMgr.RegisterInstance(old)
	return old
}

func (r *cadenceReload) captureLegacy(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var a alerting.Alert
		if err := json.NewDecoder(req.Body).Decode(&a); err != nil {
			http.Error(w, "invalid delivery", http.StatusBadRequest)
			return
		}
		for _, f := range a.Findings {
			if a.Database == "orders" && f.Category == "subscription_errors" {
				r.calls.Add(1)
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	cfg.NotificationPolicy.AllowPrivateTargets = true
	cfg.Alerting = config.AlertingConfig{Enabled: true, Engine: config.AlertingEngineLegacy,
		CheckIntervalSeconds: 5, CooldownMinutes: 15, Timezone: "UTC",
		Webhooks: []config.WebhookConfig{{Name: "local", URL: server.URL}},
		Routes:   []config.AlertRoute{{Severity: "critical", Channels: []string{"local"}}}}
}

func (r *cadenceReload) apply(t *testing.T, reject bool, whilePrepared func()) {
	t.Helper()
	// The first snapshot contains no subscriptions. Insert the subscriber
	// only after that cycle so it cannot replace the controlled read_at.
	runtimeBuilt = func(rt *databaseRuntime) {
		if rt.spec.Name != "orders" {
			return
		}
		r.built = rt
		if rt.dispatcher != r.dispatcher || fleetMgr.GetInstance("orders") != r.old {
			t.Fatal("candidate must share the existing dispatcher's control database")
		}
		eventually(t, 30*time.Second, "first candidate review", func() bool {
			return !rt.analyzer.LastSuccess().IsZero()
		})
		r.insertObservation(t)
		whilePrepared()
	}
	desired := configController.Desired()
	desired.Config.Databases[0].AnalyzerIntervalSeconds = 120
	if reject {
		// Same isolated test server. The second member names a missing database.
		desired.Config.Databases[1].Database += "_absent"
	}
	result, err := configController.Apply(t.Context(), desired.Generation, desired.Config)
	current := fleetMgr.GetInstance("orders")
	if r.built == nil {
		t.Fatalf("first member was never prepared: %v", err)
	}
	if reject {
		if !errors.Is(err, errFleetRuntimeCandidate) || !strings.Contains(err.Error(), "zaux") ||
			current != r.old || r.built.ctx.Err() == nil || poolClosed(r.old.Pool) ||
			configController.Active().Generation != desired.Generation {
			t.Fatalf("second member must reject the reload and retain orders: %v", err)
		}
		return
	}
	if err != nil || result.ComponentStatus[config.FleetDatabasesOwner] != "applied" ||
		current != r.built.inst || !poolClosed(r.old.Pool) {
		t.Fatalf("replacement did not become active: %v %v", result.ComponentStatus, err)
	}
}

func (r *cadenceReload) insertObservation(t *testing.T) {
	t.Helper()
	const create = `CREATE SUBSCRIPTION astra_cadence CONNECTION ''
        PUBLICATION astra_unused WITH (connect=false,create_slot=false,
        enabled=false,copy_data=false,slot_name=NONE)`
	if _, err := r.db.Exec(t.Context(), create); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := r.db.Exec(ctx, "DROP SUBSCRIPTION astra_cadence"); err != nil {
			t.Errorf("drop subscriber: %v", err)
		}
	})
	r.key, r.id = r.observe(t)
}

func (r *cadenceReload) submit(t *testing.T) {
	t.Helper()
	e := notify.FindingOpenedEvent("Queued", "", "orders", "subscription_errors", r.key, "critical")
	if got, err := r.dispatcher.Submit(t.Context(), e); err != nil || got.Enqueued != 1 {
		t.Fatalf("queue subscription: %+v %v", got, err)
	}
}

func (r *cadenceReload) checkRoute(t *testing.T, want string, attempts int) {
	t.Helper()
	e := notify.FindingOpenedEvent("Queued", "", "orders", "subscription_errors", r.key, "critical")
	result, err := r.dispatcher.DrainOutbox(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var matching []notify.OutboxEntry
	for _, row := range r.store.Outbox() {
		if row.DedupKey == e.DedupKey {
			matching = append(matching, row)
		}
	}
	var delivered int
	for _, call := range r.store.Deliveries() {
		if call.Event.DedupKey == e.DedupKey {
			if call.Status != "sent" || call.Event.Resolve || call.Event.Severity != "critical" {
				t.Fatalf("incorrect subscription delivery: %s", call.Status)
			}
			delivered++
		}
	}
	if len(matching) != 1 {
		t.Fatalf("expected one queued opening, got %d", len(matching))
	}
	row := matching[0]
	if row.Status != want || row.Attempts != attempts || delivered != attempts {
		t.Errorf("got %s attempts=%d captures=%d, want %s attempts=%d, drain=%+v",
			row.Status, row.Attempts, delivered, want, attempts, result)
	}
}

func (r *cadenceReload) renew(t *testing.T) {
	t.Helper()
	const q = `UPDATE sage.findings SET last_seen=clock_timestamp(),
        detail=detail||jsonb_build_object('read_at',clock_timestamp())
        WHERE id=$1 AND status='open'`
	if tag, err := r.db.Exec(t.Context(), q, r.id); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("renew active observation: %v %v", tag, err)
	}
}

func TestSubscriptionCadenceReloadOutbox(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		r := newCadenceReload(t, false)
		r.apply(t, true, func() {
			r.submit(t)
			r.checkRoute(t, "pending", 0)
		})
		r.renew(t)
		r.clock.advance = 31 * time.Second
		r.checkRoute(t, "sent", 1)
	})
	t.Run("surviving_source", func(t *testing.T) {
		r := newCadenceReload(t, false)
		r.apply(t, true, func() { r.submit(t) })
		r.renew(t)
		r.checkRoute(t, "sent", 1)
		r.clock.advance = 31 * time.Second
		r.checkRoute(t, "sent", 1)
	})
	t.Run("accepted", func(t *testing.T) {
		r := newCadenceReload(t, false)
		r.apply(t, false, func() {
			r.submit(t)
			r.checkRoute(t, "pending", 0)
		})
		r.clock.advance = 31 * time.Second
		r.checkRoute(t, "sent", 1)
		r.checkRoute(t, "sent", 1)
	})
}

func TestSubscriptionCadenceReloadLegacy(t *testing.T) {
	for _, reject := range []bool{true, false} {
		name := "accepted"
		if reject {
			name = "rejected"
		}
		t.Run(name, func(t *testing.T) {
			r := newCadenceReload(t, true)
			r.apply(t, reject, func() {
				// Hold preparation open for a complete five-second poll of
				// both managers. Require a durable decision by the current one.
				select {
				case <-time.After(6 * time.Second):
				case <-t.Context().Done():
					t.Fatal("interrupted during preparation")
				}
				const q = `SELECT count(*),count(*) FILTER
                    (WHERE status='deferred' AND channel='subscription_check')
                    FROM sage.alert_log WHERE finding_id=$1`
				var decisions, held int
				err := r.db.QueryRow(t.Context(), q, r.id).Scan(&decisions, &held)
				if err != nil || decisions != 1 || held != 1 || r.calls.Load() != 0 {
					t.Errorf("before publication: %d decisions, %d held, %d calls, err=%v",
						decisions, held, r.calls.Load(), err)
				}
			})
			if reject {
				r.renew(t)
			}
			r.awaitLog(t, r.id, "sent", "webhook:local", true)
			if n := r.calls.Load(); n != 1 {
				t.Fatalf("expected one eligible order alert, got %d", n)
			}
		})
	}
}
