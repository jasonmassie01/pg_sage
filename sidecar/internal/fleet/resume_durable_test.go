package fleet

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
)

type pausedStore struct {
	fakeFleetStore
	entered chan struct{}
	resume  chan struct{}
}

func (p *pausedStore) WriteFleetStop(ctx context.Context, stopped bool, actor string) error {
	if !stopped {
		close(p.entered)
		select {
		case <-p.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return p.fakeFleetStore.WriteFleetStop(ctx, stopped, actor)
}

func TestReviewedResumeMetaRetrySeesAnotherStop(t *testing.T) {
	h := reviewHarness(t, "")
	h.mgr.UseFleetStopStore(&fakeFleetStore{writeErr: errors.New("temporarily read-only")})
	if n, err := h.mgr.ResumeStrict("", "first"); n != 2 || err == nil {
		t.Fatalf("meta-only recovery setup: changed=%d err=%v", n, err)
	}
	store := &pausedStore{entered: make(chan struct{}), resume: make(chan struct{})}
	h.mgr.UseFleetStopStore(store)
	unblock := sync.OnceFunc(func() { close(store.resume) })
	defer unblock()
	latched := make(chan struct{})
	notify := sync.OnceFunc(func() { close(latched) })
	h.mgr.cancelInFlight = func(*DatabaseInstance) ([]int64, error) {
		notify()
		return nil, nil
	}
	r := resumeSnapshot(h.mgr, "")
	resumed := make(chan resumeResult, 1)
	go func() {
		n, err := h.mgr.ResumeReviewed(t.Context(), "", "operator", r)
		resumed <- resumeResult{n, err}
	}()
	waitForReviewStage(t, store.entered, "meta release never started")
	stopped := make(chan error, 1)
	go func() {
		_, err := h.mgr.EmergencyStopStrict("", "new owner")
		stopped <- err
	}()
	waitForReviewStage(t, latched, "new fleet stop did not latch")
	unblock()
	got := <-resumed
	if err := <-stopped; err != nil || !h.mgr.FleetStopped() {
		t.Fatalf("concurrent fleet stop lost: %v", err)
	}
	if got.n != 0 || !errors.Is(got.err, ErrResumeChanged) {
		t.Fatalf("reported success for superseded fleet release: %+v", got)
	}
	for _, inst := range h.mgr.Instances() {
		assertLatchedBy(t, h.mgr, inst, "new owner")
	}
}

func TestReviewedResumeBindsExactDatabaseVersion(t *testing.T) {
	at := time.Now()
	current := executor.EmergencyStopState{
		Stopped: true, UpdatedAt: at, UpdatedBy: "operator", TxID: "1234",
	}
	if !sameStopVersion(current, current) {
		t.Fatal("stable durable stop changed identity")
	}
	for _, change := range []func(*executor.EmergencyStopState){
		func(s *executor.EmergencyStopState) { s.Stopped = false },
		func(s *executor.EmergencyStopState) { s.UpdatedAt = at.Add(-time.Second) },
		func(s *executor.EmergencyStopState) { s.UpdatedBy = "other" },
		func(s *executor.EmergencyStopState) { s.TxID = "1235" },
		func(s *executor.EmergencyStopState) { s.TxID = "" },
	} {
		other := current
		change(&other)
		if sameStopVersion(current, other) || sameStopVersion(other, current) {
			t.Fatalf("accepted a different durable stop: %+v", other)
		}
	}
}

func TestReviewedResumeNeverPublishesAnUnsavedStopKey(t *testing.T) {
	h := newStopHarness(t, []string{"a"}, "a")
	if n, err := h.mgr.EmergencyStopStrict("a", "owner"); err == nil || n != 1 {
		t.Fatalf("expected partial stop: changed=%d err=%v", n, err)
	}
	r := resumeSnapshot(h.mgr, "a")
	if r.Targets[0].StopKey != "" || r.Targets[0].StoppedAt == nil {
		t.Fatal("failed persistence should expose the stop but withhold its resume key")
	}
	assertLatchedBy(t, h.mgr, h.mgr.GetInstance("a"), "owner")
}

func TestReviewedResumeFleetRetriesAfterUnreadableOrRewrittenMember(t *testing.T) {
	first, last := isolatedStopDB(t), isolatedStopDB(t)
	m := NewManager(&config.Config{Mode: "fleet"})
	m.RegisterInstance(restartedInstance("orders", first))
	m.RegisterInstance(restartedInstance("logs", last))
	m.UseFleetStopStore(NewPGFleetStopStore(first))
	if n, err := m.EmergencyStopStrict("", "operator"); n != 2 || err != nil {
		t.Fatalf("stopping two members: changed=%d err=%v", n, err)
	}
	r := resumeSnapshot(m, "")
	down := errors.New("logs unavailable")
	m.readStop = func(
		ctx context.Context, inst *DatabaseInstance,
	) (executor.EmergencyStopState, error) {
		if inst.Name == "logs" {
			return executor.EmergencyStopState{}, down
		}
		return readPersistedStop(ctx, inst)
	}
	if n, err := m.ResumeReviewed(t.Context(), "", "lead", r); n != 0 ||
		!errors.Is(err, down) {
		t.Fatalf("unreadable member: changed=%d err=%v", n, err)
	}
	m.readStop = nil
	persistStopRow(t, last, "dba", time.Now().Add(-time.Hour))
	if n, err := m.ResumeReviewed(t.Context(), "", "lead", r); n != 0 ||
		!errors.Is(err, ErrResumeChanged) {
		t.Fatalf("clock moved backwards: changed=%d err=%v", n, err)
	}
	assertDurableStop(t, first, "orders", "fleet")
	assertDurableStop(t, last, "logs", "fleet")
	m.ReconcileStops(t.Context())
	next := resumeSnapshot(m, "")
	if n, err := m.ResumeReviewed(t.Context(), "", "lead", next); n != 2 || err != nil {
		t.Fatalf("fresh review: changed=%d err=%v", n, err)
	}
	for _, inst := range m.Instances() {
		assertRunning(t, m, inst)
		if val, by := configValue(t, inst.Pool, "emergency_stop"); val != "false" || by != "lead" {
			t.Errorf("durable value=%q actor=%q on %s", val, by, inst.Name)
		}
	}
}

func TestReviewedResumeRefusesUnverifiedAndReplacedDurableVersions(t *testing.T) {
	pool := isolatedStopDB(t)
	m := NewManager(&config.Config{Mode: "fleet"})
	inst := restartedInstance("orders", pool)
	m.RegisterInstance(inst)
	if n, err := m.EmergencyStopStrict("orders", "before"); err != nil || n != 1 {
		t.Fatalf("initial stop: changed=%d err=%v", n, err)
	}
	r := resumeSnapshot(m, "orders")
	persistStopRow(t, pool, "replacement", time.Now())
	if n, err := m.ResumeReviewed(t.Context(), "orders", "lead", r); n != 0 ||
		!errors.Is(err, ErrResumeChanged) {
		t.Fatalf("replaced durable stop: changed=%d err=%v", n, err)
	}
	m.mu.Lock()
	inst.stopUnsaved = true
	m.mu.Unlock()
	if n, err := m.ResumeReviewed(t.Context(), "orders", "lead", r); n != 0 ||
		!errors.Is(err, ErrResumeChanged) {
		t.Fatalf("unverified durable stop: changed=%d err=%v", n, err)
	}
	if val, by := configValue(t, pool, "emergency_stop"); val != "true" || by != "replacement" {
		t.Fatalf("rewrote durable stop: %q by %q", val, by)
	}
	assertLatchedBy(t, m, inst, "before")
}

func TestReviewedResumeRollsBackScopeOnFailure(t *testing.T) {
	pool := isolatedStopDB(t)
	m := NewManager(&config.Config{Mode: "fleet"})
	m.RegisterInstance(restartedInstance("orders", pool))
	if n, err := m.EmergencyStopStrict("", "owner"); n != 1 || err != nil {
		t.Fatalf("initial stop: changed=%d err=%v", n, err)
	}
	_, err := pool.Exec(t.Context(), `ALTER TABLE sage.config
		ADD CONSTRAINT keep_scope CHECK (
			key <> 'emergency_stop_scope' OR value = 'fleet') NOT VALID`)
	if err != nil {
		t.Fatal(err)
	}
	n, err := m.ResumeReviewed(t.Context(), "", "lead", resumeSnapshot(m, ""))
	var failure *EmergencyStopError
	if n != 0 || !errors.As(err, &failure) || failure.Failed["orders"] == nil {
		t.Fatalf("scope failure: changed=%d err=%v", n, err)
	}
	assertDurableStop(t, pool, "orders", "fleet")
	assertLatchedBy(t, m, m.GetInstance("orders"), "owner")
}
