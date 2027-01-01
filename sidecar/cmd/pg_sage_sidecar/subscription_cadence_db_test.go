package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/alerting"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/startup"
)

// Keep the actual runtime constructor and shared dispatcher. Replace only
// transport and the control queue. The subscriber and its clock are real.
type cadenceFixture struct {
	db    *pgxpool.Pool
	store *notify.MemoryStore
}

type cadenceSink struct{}

func (cadenceSink) Type() string                                             { return "local" }
func (cadenceSink) Send(context.Context, notify.Channel, notify.Event) error { return nil }

func newCadenceFixture(t *testing.T, initial int) cadenceFixture {
	t.Helper()
	preserveFleetRuntimeGlobals(t)
	stubCloudTelemetryOffline(t)
	old := alertingRuntime
	alertingRuntime = newAlertingOwner()
	t.Cleanup(func() { alertingRuntime = old })
	cfg = config.DefaultConfig()
	cfg.Collector.IntervalSeconds, cfg.Analyzer.IntervalSeconds = initial, initial
	cfg.LLM.Enabled, cfg.SelfConfig.Enabled = false, false
	cfg.SchemaLint.Enabled, cfg.Migration.Enabled = false, false
	cfg.Audit.PGAudit.Correlate = false
	configController = config.NewConfigController(cfg, nil, &config.MonitorSettings{})
	p := bootstrapped(t, "alert_cadence")
	const create = `CREATE SUBSCRIPTION astra_cadence CONNECTION ''
        PUBLICATION astra_unused WITH (connect=false,create_slot=false,
        enabled=false,copy_data=false,slot_name=NONE)`
	if _, err := p.Exec(t.Context(), create); err != nil {
		t.Fatalf("create disconnected subscriber: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := p.Exec(ctx, "DROP SUBSCRIPTION astra_cadence"); err != nil {
			t.Errorf("drop disconnected subscriber: %v", err)
		}
	})
	store := notify.NewMemoryStore()
	id := store.AddChannel(notify.Channel{Name: "local", Type: "local", Enabled: true})
	store.AddRule(notify.Rule{Event: "finding_opened", MinSeverity: "info",
		Enabled: true, ChannelID: id})
	d := notify.NewDispatcherWithStore(store, func(string, string, ...any) {})
	d.RegisterSender(cadenceSink{})
	d.UseOutbox(store)
	notifyDispatchersMu.Lock()
	notifyDispatchers[p] = d
	notifyDispatchersMu.Unlock()
	t.Cleanup(func() {
		notifyDispatchersMu.Lock()
		defer notifyDispatchersMu.Unlock()
		delete(notifyDispatchers, p)
	})
	return cadenceFixture{db: p, store: store}
}

func (f cadenceFixture) member(t *testing.T, name string, collect, analyze int) *databaseRuntime {
	t.Helper()
	disabled := false
	db := config.DatabaseConfig{Name: name, CollectorIntervalSeconds: collect,
		AnalyzerIntervalSeconds: analyze, LLMEnabled: &disabled}
	spec := databaseRuntimeSpec{Scope: "fleet", Name: name, Config: db,
		Parent: t.Context(), Pool: f.db, ControlPool: f.db}
	rt := newDatabaseRuntime(spec, &startup.CheckResult{PGVersionNum: detectPGVersion(f.db)})
	t.Cleanup(func() {
		rt.cancel()
		rt.workers.Wait()
	})
	return rt
}

// The analyzer just wrote an observation collected 90s earlier. Prove that
// identity, epoch and catalog checks allow it at the slow cadence only.
func (f cadenceFixture) observe(t *testing.T) (string, int64) {
	t.Helper()
	const q = `INSERT INTO sage.findings
        (category,severity,object_type,object_identifier,title,detail)
        SELECT 'subscription_errors','critical','subscription','subscription-oid:'||oid::text,
            'Subscription astra_cadence is disabled',
            jsonb_build_object('subscription_oid',oid::bigint,'subscription',subname,
                'enabled',false,'read_at',clock_timestamp()-interval '90 seconds')
        FROM pg_catalog.pg_subscription WHERE subname='astra_cadence'
          AND subdbid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
        RETURNING object_identifier,id`
	var key string
	var id int64
	if err := f.db.QueryRow(t.Context(), q).Scan(&key, &id); err != nil {
		t.Fatal(err)
	}
	for _, seconds := range []int{30, 120} {
		r, err := notify.ReadSubscription(t.Context(), f.db, "subscription_errors", key,
			"critical", time.Duration(seconds)*time.Second)
		if err != nil || r.ID != id || r.Verified != (seconds == 120) {
			t.Fatalf("fixture at %ds: id=%d verified=%v err=%v", seconds, r.ID, r.Verified, err)
		}
	}
	return key, id
}

func changeMemberIntervals(t *testing.T, collect, analyze int) {
	t.Helper()
	current := configController.Desired()
	next := current.Config
	next.Collector.IntervalSeconds, next.Analyzer.IntervalSeconds = collect, analyze
	applied, err := configController.Apply(t.Context(), current.Generation, next)
	if err != nil || applied.ComponentStatus[config.MonitoringOwner] != "applied" {
		t.Fatalf("apply live monitoring intervals: %v, %v", applied.ComponentStatus, err)
	}
	bad := configController.Desired()
	bad.Config.Collector.IntervalSeconds = -1
	if _, err := configController.Apply(t.Context(), bad.Generation, bad.Config); err == nil ||
		configController.Active().Generation != bad.Generation {
		t.Fatalf("bad interval changed active generation %d: %v", bad.Generation, err)
	}
}

func TestSubscriptionCadenceOutbox(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		start, collect, analyze int
		want                    map[string]bool
	}{
		{"faster", 120, 30, 30, map[string]bool{"collector": true, "analyzer": true}},
		{"slower", 30, 120, 30,
			map[string]bool{"inherited": true, "collector": true, "analyzer": true}},
		{"unbound", 120, 0, 0,
			map[string]bool{"inherited": true, "collector": true, "analyzer": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCadenceFixture(t, tc.start)
			if tc.collect == 0 {
				configController = nil
			}
			key, _ := f.observe(t)
			var d *notify.Dispatcher
			for _, db := range []struct {
				name             string
				collect, analyze int
			}{
				{"inherited", 0, 0}, {"collector", 120, 0}, {"analyzer", 0, 120}, {"pinned", 30, 30},
			} {
				rt := f.member(t, db.name, db.collect, db.analyze)
				if d != nil && rt.dispatcher != d {
					t.Fatal("fleet members lost their shared dispatcher")
				}
				d = rt.dispatcher
				e := notify.FindingOpenedEvent("Queued", "", db.name,
					"subscription_errors", key, "critical")
				if got, err := d.Submit(t.Context(), e); err != nil || got.Enqueued != 1 {
					t.Fatalf("%s submit: %+v %v", db.name, got, err)
				}
			}
			if tc.collect > 0 {
				changeMemberIntervals(t, tc.collect, tc.analyze)
			}
			checkCadenceOutbox(t, f, d, tc.want)
		})
	}
}

func checkCadenceOutbox(t *testing.T, f cadenceFixture, d *notify.Dispatcher,
	want map[string]bool,
) {
	t.Helper()
	got, err := d.DrainOutbox(t.Context())
	expected := notify.DrainResult{Sent: len(want), Retried: 4 - len(want)}
	if err != nil || got != expected {
		t.Errorf("drain %+v, want %+v: %v", got, expected, err)
	}
	rows, sent := f.store.Outbox(), f.store.Deliveries()
	if len(rows) != 4 || len(sent) != len(want) {
		t.Errorf("%d entries and %d attempts, want 4 and %d", len(rows), len(sent), len(want))
	}
	for _, row := range rows {
		status := "pending"
		if want[row.Database] {
			status = "sent"
		}
		if row.Status != status || status == "pending" && row.Attempts != 0 {
			t.Errorf("%s status %s attempts %d, want %s",
				row.Database, row.Status, row.Attempts, status)
		}
	}
	for _, attempt := range sent {
		db, _ := attempt.Event.Data["database"].(string)
		if !want[db] || attempt.Status != "sent" || attempt.Event.Resolve {
			t.Errorf("unexpected transport for %q, status %q", db, attempt.Status)
		}
	}
}

type cadenceCapture struct {
	count atomic.Int32
	last  atomic.Pointer[alerting.Alert]
}

func (c *cadenceCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.count.Add(1)
	received := &alerting.Alert{}
	if err := json.NewDecoder(r.Body).Decode(received); err != nil {
		http.Error(w, "invalid alert", http.StatusBadRequest)
		return
	}
	c.last.Store(received)
	w.WriteHeader(http.StatusOK)
}

func TestSubscriptionCadenceLegacy(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		initial, override, live int
		hold                    bool
	}{
		{"member", 120, 30, 0, true},
		{"faster", 120, 0, 30, true},
		{"slower", 30, 0, 120, false},
		{"unbound", 30, 120, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCadenceFixture(t, tc.initial)
			capture := new(cadenceCapture)
			server := httptest.NewServer(capture)
			t.Cleanup(server.Close)
			cfg.NotificationPolicy.AllowPrivateTargets = true
			cfg.Alerting = config.AlertingConfig{
				Enabled: true, Engine: config.AlertingEngineLegacy,
				CheckIntervalSeconds: 5, CooldownMinutes: 15, Timezone: "UTC",
				Webhooks: []config.WebhookConfig{{Name: "local", URL: server.URL}},
				Routes:   []config.AlertRoute{{Severity: "critical", Channels: []string{"local"}}},
			}
			configController = config.NewConfigController(cfg, nil, &config.MonitorSettings{})
			if tc.name == "unbound" {
				configController = nil
			}
			rt := f.member(t, "orders", tc.override, tc.override)
			rt.startMonitorExtensions()
			if tc.live > 0 {
				changeMemberIntervals(t, tc.live, tc.live)
			}
			key, id := f.observe(t)
			if tc.hold {
				f.checkDeferred(t, id, capture)
			}
			f.awaitLog(t, id, "sent", "webhook:local", tc.hold)
			a := capture.last.Load()
			if a == nil || capture.count.Load() != 1 || a.Database != "orders" ||
				a.Severity != "critical" || a.Resolved || a.Reminder || len(a.Findings) != 1 ||
				a.Findings[0].ID != id || a.Findings[0].ObjectIdentifier != key {
				t.Fatalf("expected one current critical for orders, calls=%d", capture.count.Load())
			}
		})
	}
}

func (f cadenceFixture) checkDeferred(t *testing.T, id int64, capture *cadenceCapture) {
	t.Helper()
	f.awaitLog(t, id, "deferred", "subscription_check", false)
	if capture.count.Load() != 0 {
		t.Fatalf("old reading reached transport %d times", capture.count.Load())
	}
	const refresh = `UPDATE sage.findings SET last_seen=clock_timestamp(),
        detail=detail || jsonb_build_object('read_at',clock_timestamp())
        WHERE id=$1 AND status='open'`
	if tag, err := f.db.Exec(t.Context(), refresh, id); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("renew subscriber reading: %v %v", tag, err)
	}
}

// Wait on persisted decisions. A missing poll cannot satisfy the negative control.
func (f cadenceFixture) awaitLog(t *testing.T, id int64, status, channel string, afterHold bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const q = `SELECT COALESCE(max(status),''),COALESCE(max(channel),''),count(*)
        FROM sage.alert_log WHERE finding_id=$1 AND (NOT $2 OR status <> 'deferred')`
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		var got, route string
		var count int
		if err := f.db.QueryRow(ctx, q, id, afterHold).Scan(&got, &route, &count); err != nil {
			t.Fatalf("read legacy decision: %v", err)
		}
		if count > 0 {
			if count != 1 || got != status || route != channel {
				t.Fatalf("got %d %s via %s, want one %s via %s", count, got, route, status, channel)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("no legacy %s decision for finding %d", status, id)
		case <-ticker.C:
		}
	}
}
