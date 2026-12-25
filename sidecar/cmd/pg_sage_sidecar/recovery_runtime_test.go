package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/notify"
)

type recoveryTestSink struct{}

func (recoveryTestSink) Type() string { return "offline" }

func (recoveryTestSink) Send(context.Context, notify.Channel, notify.Event) error {
	return fmt.Errorf("no runtime test event should reach transport")
}

// This test exercises the production registration. A valid-looking page for
// an absent plan is cancelled only by a live authoritative runtime. Followers
// and unbound/startup workers must defer it before any delivery attempt.
func TestRecoveryRuntimeGuardsSharedDispatcher(t *testing.T) {
	keepFleetLeader(t)
	setFleetLeader(tickedStubElector(t, true))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	rt := reviewRuntime(t, ctx, "recovery_wiring", false)
	m := notify.NewMemoryStore()
	ch := m.AddChannel(notify.Channel{Name: "test", Type: "offline", Enabled: true})
	m.AddRule(notify.Rule{ChannelID: ch, Event: "action_failed",
		MinSeverity: "critical", Enabled: true})
	d := notify.NewDispatcherWithStore(m, func(string, string, ...any) {})
	d.RegisterSender(recoveryTestSink{})
	d.UseOutbox(m)
	rt.dispatcher = d
	rt.executor = executor.New(rt.spec.Pool, rt.cfg, time.Now(), func(string, string, ...any) {})
	if ticker := rt.buildPlanEngine(); ticker == nil {
		t.Fatal("runtime failed to build the plan engine")
	}
	checkRuntimeGuard(t, d, m, rt.spec.Name, "active", "cancelled")
	setFleetLeader(tickedStubElector(t, false))
	checkRuntimeGuard(t, d, m, rt.spec.Name, "follower", "pending")
	setFleetLeader(tickedStubElector(t, true))
	stop()
	checkRuntimeGuard(t, d, m, rt.spec.Name, "stopped", "pending")
}

func checkRuntimeGuard(t *testing.T, d *notify.Dispatcher, m *notify.MemoryStore,
	name, key, want string) {
	t.Helper()
	evt := notify.Event{Type: "action_failed", Severity: "critical", Subject: "fixture",
		DedupKey: key, Data: map[string]any{"database": name,
			notify.DataPlanRecovery: "failed", notify.DataRollbackFailed: true,
			notify.DataRecoveryTicket: "14/e5cbeba4-8d4e-4df7-8cd5-b51fdb093a08",
			notify.DataRecoveryUntil:  time.Now().Add(time.Hour).Format(time.RFC3339Nano)}}
	if r, err := d.Submit(t.Context(), evt); err != nil || r.Enqueued != 1 {
		t.Fatalf("%s submit=%+v err=%v", key, r, err)
	}
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 0 || r.Failed != 0 {
		t.Fatalf("%s drain=%+v err=%v", key, r, err)
	}
	for _, row := range m.Outbox() {
		if row.DedupKey == key && row.Status == want && row.Attempts == 0 {
			return
		}
	}
	t.Fatalf("%s should have status %s and no transport attempts", key, want)
}
