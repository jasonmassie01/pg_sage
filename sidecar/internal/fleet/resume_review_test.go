package fleet

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func resumeSnapshot(m *DatabaseManager, name string) ResumeReview {
	view := m.FleetStatus()
	r := ResumeReview{Scope: name, FleetStoppedAt: view.Summary.FleetStoppedAt}
	if name == "" {
		r.Scope = "all"
	}
	for _, db := range view.Databases {
		if name == "" || db.Name == name {
			id := db.DatabaseID
			r.Targets = append(r.Targets, ResumeTarget{
				Name: db.Name, DatabaseID: &id, StoppedAt: db.EmergencyStoppedAt,
				RegistrationKey: db.RegistrationKey, StopKey: db.StopKey,
			})
		}
	}
	return r
}

func reviewHarness(t *testing.T, name string) *stopHarness {
	t.Helper()
	h := newStopHarness(t, []string{"a", "b"})
	if changed, err := h.mgr.EmergencyStopStrict(name, "owner"); changed < 1 || err != nil {
		t.Fatalf("stop %s: changed=%d err=%v", name, changed, err)
	}
	return h
}

func TestReviewedResumeRejectsMalformedOrUnverified(t *testing.T) {
	h := reviewHarness(t, "a")
	for _, pair := range []struct {
		name   string
		change func(r *ResumeReview)
	}{
		{"nil", func(r *ResumeReview) { *r = ResumeReview{} }},
		{"no scope", func(r *ResumeReview) { r.Scope = "" }},
		{"missing name", func(r *ResumeReview) { r.Targets[0].Name = "" }},
		{"duplicate", func(r *ResumeReview) { r.Targets = append(r.Targets, r.Targets[0]) }},
		{"negative", func(r *ResumeReview) { *r.Targets[0].DatabaseID = -1 }},
		{"no identity", func(r *ResumeReview) { r.Targets[0].DatabaseID = nil }},
		{"blank runtime", func(r *ResumeReview) { r.Targets[0].RegistrationKey = "   " }},
		{"zero stop", func(r *ResumeReview) { r.Targets[0].StoppedAt = &time.Time{} }},
		{"missing runtime", func(r *ResumeReview) { r.Targets[0].RegistrationKey = "" }},
		{"missing stop", func(r *ResumeReview) { r.Targets[0].StoppedAt = nil }},
		{"missing stop key", func(r *ResumeReview) { r.Targets[0].StopKey = "" }},
		{"blank stop key", func(r *ResumeReview) { r.Targets[0].StopKey = "  " }},
		{"zero latch", func(r *ResumeReview) { r.FleetStoppedAt = &time.Time{} }},
	} {
		t.Run(pair.name, func(t *testing.T) {
			r := resumeSnapshot(h.mgr, "a")
			pair.change(&r)
			n, err := h.mgr.ResumeReviewed(t.Context(), "a", "owner", r)
			if n != 0 || !errors.Is(err, ErrInvalidResumeReview) {
				t.Fatalf("invalid review: changed=%d err=%v", n, err)
			}
			assertLatchedBy(t, h.mgr, h.mgr.GetInstance("a"), "owner")
		})
	}
}

func TestReviewedResumeBindsFleetAndStopTimesExactly(t *testing.T) {
	h := reviewHarness(t, "")
	for _, clock := range []string{"runtime", "stop", "stop key", "fleet", "no latch"} {
		r := resumeSnapshot(h.mgr, "")
		switch clock {
		case "runtime":
			r.Targets[0].RegistrationKey = "different"
		case "stop key":
			r.Targets[0].StopKey = "other"
		case "stop":
			d := r.Targets[0].StoppedAt.Add(-time.Nanosecond)
			r.Targets[0].StoppedAt = &d
		case "fleet":
			d := r.FleetStoppedAt.Add(time.Nanosecond)
			r.FleetStoppedAt = &d
		case "no latch":
			r.FleetStoppedAt = nil
		}
		n, err := h.mgr.ResumeReviewed(t.Context(), "", "operator", r)
		if !errors.Is(err, ErrResumeChanged) || n != 0 || !h.mgr.FleetStopped() {
			t.Fatalf("%s mismatch: changed=%d err=%v", clock, n, err)
		}
	}
}

func TestReviewedResumeBindsRunningRosterAndAllowsReordering(t *testing.T) {
	h := reviewHarness(t, "a")
	r := resumeSnapshot(h.mgr, "")
	if r.FleetStoppedAt != nil || len(r.Targets) != 2 {
		t.Fatalf("unexpected snapshot: %+v", r)
	}
	// A stopped database and one unrelated running one. The roster is part
	// of a fleet action, even if no member is being resumed there yet.
	*r.Targets[1].DatabaseID = 17
	if n, err := h.mgr.ResumeReviewed(t.Context(), "", "op", r); n != 0 ||
		!errors.Is(err, ErrResumeChanged) {
		t.Fatalf("replaced registration: changed=%d err=%v", n, err)
	}
	r = resumeSnapshot(h.mgr, "")
	r.Targets[0], r.Targets[1] = r.Targets[1], r.Targets[0]
	n, err := h.mgr.ResumeReviewed(t.Context(), "", "op", r)
	if err != nil || n != 1 || h.mgr.FleetStopped() {
		t.Fatalf("reordered: changed=%d err=%v", n, err)
	}
	for _, inst := range h.mgr.Instances() {
		assertRunning(t, h.mgr, inst)
	}
}

func TestReviewedResumeRequiresAStop(t *testing.T) {
	h := newStopHarness(t, []string{"a"})
	for _, name := range []string{"a", ""} {
		r := resumeSnapshot(h.mgr, name)
		if name != "" {
			old := time.Now().Add(-time.Minute)
			r.Targets[0].StoppedAt = &old
			r.Targets[0].StopKey = "prior-stop"
		}
		n, err := h.mgr.ResumeReviewed(t.Context(), name, "owner", r)
		if !errors.Is(err, ErrResumeChanged) || n != 0 {
			t.Fatalf("running review: changed=%d err=%v", n, err)
		}
	}
	if _, written := h.persistedState("a"); written {
		t.Fatal("running review rewrote a durable flag")
	}
}

func TestReviewedResumePersistenceFailure(t *testing.T) {
	h := reviewHarness(t, "a")
	h.mu.Lock()
	h.failing["a"] = true
	h.mu.Unlock()
	r := resumeSnapshot(h.mgr, "a")
	n, err := h.mgr.ResumeReviewed(t.Context(), "a", "owner", r)
	var failure *EmergencyStopError
	if n != 0 || !errors.As(err, &failure) || failure.Failed["a"] == nil {
		t.Fatalf("write failure: changed=%d err=%v", n, err)
	}
	assertLatchedBy(t, h.mgr, h.mgr.GetInstance("a"), "owner")
	if stopped, ok := h.persistedState("a"); !ok || !stopped {
		t.Fatalf("write failure lost durable stop: %v %v", stopped, ok)
	}
}

func TestReviewedResumeStopsOnCancellationOrReadOnlyView(t *testing.T) {
	h := reviewHarness(t, "a")
	r := resumeSnapshot(h.mgr, "a")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if n, err := h.mgr.ResumeReviewed(ctx, "a", "owner", r); n != 0 ||
		!errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: changed=%d err=%v", n, err)
	}
	view := &DatabaseManager{readOnly: true}
	if n, err := view.ResumeReviewed(t.Context(), "a", "owner", r); n != 0 ||
		!errors.Is(err, ErrReadOnlyView) {
		t.Fatalf("read-only: changed=%d err=%v", n, err)
	}
	assertLatchedBy(t, h.mgr, h.mgr.GetInstance("a"), "owner")
}

func TestReviewedResumeCannotOutrunReplacement(t *testing.T) {
	h := reviewHarness(t, "a")
	r := resumeSnapshot(h.mgr, "a")
	started := make(chan struct{})
	proceed := make(chan struct{})
	replaced := make(chan error, 1)
	newer := newFleetMember("a")
	newer.DatabaseID = 23
	go func() {
		replaced <- h.mgr.ReplaceInstance(t.Context(), "a", newer,
			func(context.Context, *DatabaseInstance) error {
				close(started)
				<-proceed
				return nil
			})
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(proceed)
		t.Fatal("replacement did not start")
	}
	reply := startReviewedResume(t.Context(), h.mgr, r)
	close(proceed)
	if err := <-replaced; err != nil {
		t.Fatal(err)
	}
	got := <-reply
	if got.n != 0 || !errors.Is(got.err, ErrResumeChanged) {
		t.Fatalf("racing replacement: %+v", got)
	}
	assertLatchedBy(t, h.mgr, newer, "owner")
}

type resumeResult struct {
	n   int
	err error
}

func startReviewedResume(
	ctx context.Context, m *DatabaseManager, r ResumeReview,
) <-chan resumeResult {
	done := make(chan resumeResult, 1)
	go func() {
		n, err := m.ResumeReviewed(ctx, "a", "operator", r)
		done <- resumeResult{n, err}
	}()
	return done
}

func waitForReviewStage(t *testing.T, signal <-chan struct{}, failed string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal(failed)
	}
}

func TestReviewedResumeBlocksPublicationButNeverBlocksEmergencyStop(t *testing.T) {
	h := reviewHarness(t, "a")
	r := resumeSnapshot(h.mgr, "a")
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	persist := h.mgr.persistStop
	h.mgr.persistStop = func(ctx context.Context, inst *DatabaseInstance, s bool, a string) error {
		if !s {
			close(entered)
			<-release
		}
		return persist(ctx, inst, s, a)
	}
	latched := make(chan struct{})
	h.mgr.cancelInFlight = func(*DatabaseInstance) ([]int64, error) {
		close(latched)
		return nil, nil
	}
	reply := startReviewedResume(t.Context(), h.mgr, r)
	waitForReviewStage(t, entered, "resume never attempted persistence")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := h.mgr.WithLifecycle(ctx, func(*LifecycleMutation) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("publication not protected during persistence: %v", err)
	}
	stopped := make(chan error, 1)
	go func() {
		_, err := h.mgr.EmergencyStopStrict("a", "second")
		stopped <- err
	}()
	waitForReviewStage(t, latched, "emergency stop could not latch immediately")
	unblock()
	got := <-reply
	if got.n != 0 || !errors.Is(got.err, ErrResumeChanged) {
		t.Fatalf("newer stop should win: %+v", got)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	assertLatchedBy(t, h.mgr, h.mgr.GetInstance("a"), "second")
}

func TestReviewedResumeRejectsMissingRequestContext(t *testing.T) {
	h := reviewHarness(t, "a")
	r := resumeSnapshot(h.mgr, "a")
	for _, req := range []struct {
		ctx   context.Context
		actor string
	}{{nil, "operator"}, {t.Context(), ""}} {
		n, err := h.mgr.ResumeReviewed(req.ctx, "a", req.actor, r)
		if !errors.Is(err, ErrInvalidResumeReview) || n != 0 {
			t.Fatalf("unattributed request: changed=%d err=%v", n, err)
		}
	}
	assertLatchedBy(t, h.mgr, h.mgr.GetInstance("a"), "owner")
}

func TestReviewedResumeOnlyWritesTheConfirmedStoppedMembers(t *testing.T) {
	h := reviewHarness(t, "a")
	store := &fakeFleetStore{}
	h.mgr.UseFleetStopStore(store)
	scopes := useScopeLog(h.mgr)
	r := resumeSnapshot(h.mgr, "")
	n, err := h.mgr.ResumeReviewed(t.Context(), "", "operator", r)
	if n != 1 || err != nil {
		t.Fatalf("mixed release: changed=%d err=%v", n, err)
	}
	if _, written := h.persistedState("b"); written {
		t.Error("overwrote a running database's durable state without approval")
	}
	if writes := store.written(); len(writes) > 0 || len(scopes.scope) > 0 {
		t.Errorf("rewrote untouched fleet keys: %v or %v", writes, scopes.scope)
	}
	if stopped, written := h.persistedState("a"); !written || stopped {
		t.Errorf("did not clear approved stop: stopped=%v written=%v", stopped, written)
	}
	assertRunning(t, h.mgr, h.mgr.GetInstance("a"))
}

func TestReviewedResumeClearsReviewedFleetKey(t *testing.T) {
	h := reviewHarness(t, "")
	store := &fakeFleetStore{}
	h.mgr.UseFleetStopStore(store)
	scopes := useScopeLog(h.mgr)
	r := resumeSnapshot(h.mgr, "")
	n, err := h.mgr.ResumeReviewed(t.Context(), "", "operator", r)
	if n != 2 || err != nil || h.mgr.FleetStopped() {
		t.Fatalf("fleet release: changed=%d err=%v", n, err)
	}
	if writes := store.written(); len(writes) != 1 || writes[0] != "false by operator" {
		t.Fatalf("fleet latch not persisted: %v", writes)
	}
	for _, name := range []string{"a", "b"} {
		if fleet, ok := scopes.scope[name]; !ok || fleet {
			t.Fatalf("did not clear fleet scope on %s: %v", name, scopes.scope)
		}
		assertRunning(t, h.mgr, h.mgr.GetInstance(name))
	}
}

func TestReviewedResumeCannotOvertakePendingStop(t *testing.T) {
	h := reviewHarness(t, "a")
	started, proceed := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(proceed) })
	defer unblock()
	h.mgr.cancelInFlight = func(*DatabaseInstance) ([]int64, error) {
		close(started)
		<-proceed
		return nil, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := h.mgr.EmergencyStopStrict("a", "incident lead")
		done <- err
	}()
	waitForReviewStage(t, started, "second stop never latched")
	r := resumeSnapshot(h.mgr, "a")
	if r.Targets[0].StopKey != "" {
		t.Fatal("pending stop was offered for release")
	}
	// Even a caller with the exact pending identity cannot outrun the stop.
	h.mgr.mu.RLock()
	r.Targets[0].StopKey = h.mgr.instances["a"].stopKey
	h.mgr.mu.RUnlock()
	n, err := h.mgr.ResumeReviewed(t.Context(), "a", "operator", r)
	if n != 0 || !errors.Is(err, ErrResumeChanged) {
		t.Fatalf("resume overtook a pending stop: changed=%d err=%v", n, err)
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertLatchedBy(t, h.mgr, h.mgr.GetInstance("a"), "incident lead")
}

func TestReviewedResumeRacingReleasesCountOnce(t *testing.T) {
	h := reviewHarness(t, "a")
	r := resumeSnapshot(h.mgr, "a")
	start := make(chan struct{})
	results := make(chan resumeResult, 8)
	for range cap(results) {
		go func() {
			<-start
			n, err := h.mgr.ResumeReviewed(t.Context(), "a", "operator", r)
			results <- resumeResult{n, err}
		}()
	}
	close(start)
	wins := 0
	for range cap(results) {
		got := <-results
		switch {
		case got.err == nil && got.n == 1:
			wins++
		case got.n == 0 && errors.Is(got.err, ErrResumeChanged):
		default:
			t.Fatalf("unexpected racing release: %+v", got)
		}
	}
	if wins != 1 {
		t.Fatalf("expected one successful release, got %d", wins)
	}
	assertRunning(t, h.mgr, h.mgr.GetInstance("a"))
}

func TestReviewedResumeMetaOnlyRetryDoesNotRewriteMembers(t *testing.T) {
	h := reviewHarness(t, "")
	store := &fakeFleetStore{writeErr: errors.New("meta unavailable")}
	h.mgr.UseFleetStopStore(store)
	before := resumeSnapshot(h.mgr, "")
	n, err := h.mgr.ResumeReviewed(t.Context(), "", "operator", before)
	var failure *EmergencyStopError
	if n != 2 || !errors.As(err, &failure) || failure.Failed[FleetStopKey] == nil ||
		!h.mgr.FleetStopped() {
		t.Fatalf("failed fleet release: changed=%d err=%v", n, err)
	}
	for _, inst := range h.mgr.Instances() {
		assertRunning(t, h.mgr, inst)
	}
	store.writeErr = nil
	h.failing["a"], h.failing["b"] = true, true
	if n, err = h.mgr.ResumeReviewed(t.Context(), "", "operator", before); n != 0 ||
		!errors.Is(err, ErrResumeChanged) || !h.mgr.FleetStopped() {
		t.Fatalf("stale retry released a fleet latch: changed=%d err=%v", n, err)
	}
	retry := resumeSnapshot(h.mgr, "")
	if n, err = h.mgr.ResumeReviewed(t.Context(), "", "operator", retry); n != 0 ||
		err != nil || h.mgr.FleetStopped() {
		t.Fatalf("reviewed retry failed: changed=%d err=%v", n, err)
	}
	if writes := store.written(); len(writes) != 1 || writes[0] != "false by operator" {
		t.Fatalf("unexpected fleet latch writes: %v", writes)
	}
}

func TestReviewedResumeRejectsRecycledRunningRegistration(t *testing.T) {
	h := reviewHarness(t, "a")
	r := resumeSnapshot(h.mgr, "")
	previous := h.mgr.GetInstance("b")
	replacement := newFleetMember("b")
	replacement.DatabaseID = previous.DatabaseID
	replacement.RegisteredAt = previous.RegisteredAt
	h.mgr.RegisterInstance(replacement)
	if replacement.RegistrationKey() == previous.RegistrationKey() {
		t.Fatal("new registration reused a prior identity")
	}
	n, err := h.mgr.ResumeReviewed(t.Context(), "", "operator", r)
	if n != 0 || !errors.Is(err, ErrResumeChanged) {
		t.Fatalf("accepted a recycled registration: changed=%d err=%v", n, err)
	}
	assertLatchedBy(t, h.mgr, h.mgr.GetInstance("a"), "owner")
	assertRunning(t, h.mgr, replacement)
}
