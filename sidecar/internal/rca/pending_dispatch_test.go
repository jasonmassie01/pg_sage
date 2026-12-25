package rca

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

// applyPersistResults runs under the same cycle lock as dispatch. The real
// concurrent ticker and outbox paths are exercised in store_dispatch_db_test.
func TestFirstPageBoundedQueuePrefersOpenEvents(t *testing.T) {
	var warning string
	e := NewEngine(testRCACfg(), func(level, pattern string, args ...any) {
		if strings.EqualFold(level, "warn") {
			warning = fmt.Sprintf(pattern, args...)
		}
	})
	e.WithDispatcher(&recordingDispatcher{})
	for i := range 100 {
		kind := "incident_detected"
		if i == 4 || i == 44 {
			kind = "incident_resolved"
		}
		e.pending = append(e.pending, pending(Incident{ID: fmt.Sprint(i)}, kind))
	}
	e.incidents = []Incident{{ID: "new"}}
	e.trackFor("new").notifyDetected = true
	batch, _ := e.applyPersistResults([]persistResult{{id: "new", inserted: true}})
	if len(batch) != 100 || len(e.pending) != 100 || batch[0].incident.ID != "0" ||
		batch[4].incident.ID != "5" || batch[43].incident.ID != "44" ||
		batch[99].incident.ID != "new" || !strings.Contains(warning, "incident_resolved") {
		t.Fatalf("bad eviction: count %d, warning %q", len(batch), warning)
	}
}

type checkDeadline struct {
	events    []notify.Event
	remaining time.Duration
}

func (d *checkDeadline) SubmitWithOutcomes(ctx context.Context, ev notify.Event) (
	notify.DispatchResult, []notify.ChannelOutcome, error,
) {
	deadline, _ := ctx.Deadline()
	d.remaining = time.Until(deadline)
	d.events = append(d.events, ev)
	return notify.DispatchResult{Delivered: 1}, nil, ctx.Err()
}

func TestFirstPageDetachedDispatchForDurableResolution(t *testing.T) {
	pool, _ := lifecycleDB(t)
	eng, db := lifecycleEngine(t, pool)
	fd := &failingDispatcher{}
	eng.WithDispatcher(fd)
	now := time.Now()
	eng.incidents = []Incident{{
		ID: "ac690065-8594-4e11-8413-fa19394e7f2e", DatabaseName: db, Severity: "critical",
		RootCause: "restored", Source: "deterministic", ResolvedAt: &now,
		DetectedAt: now, LastDetectedAt: now,
		OccurrenceCount: 1, SignalIDs: []string{"disk_full"}, CausalChain: []ChainLink{},
		AffectedObjects: []string{},
	}}
	if err := eng.PersistIncidents(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	if len(eng.incidents) != 0 || !eng.HasPending() || fd.calls != 1 {
		t.Fatalf("lost resolution after incident removal: %+v, %d", eng.pending, fd.calls)
	}
	d := &checkDeadline{}
	eng.WithDispatcher(d)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := eng.PersistIncidents(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if eng.HasPending() || d.remaining <= 0 || d.remaining > 10*time.Second ||
		len(d.events) != 1 || d.events[0].Type != "incident_resolved" {
		t.Fatalf("pending %v, deadline %v, deliveries %+v", eng.HasPending(), d.remaining, d.events)
	}
}

func TestFirstPageBatchBeforeModelAndOneWorker(t *testing.T) {
	pool, _ := lifecycleDB(t)
	eng, db := lifecycleEngine(t, pool)
	rec := &recordingDispatcher{}
	eng.WithDispatcher(rec)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered, release := make(chan int, 5), make(chan struct{})
	s := newNarrServer(t, func(_ int, w http.ResponseWriter) {
		entered <- len(rec.byType("incident_detected"))
		<-release
		writeCompletion(w, groundedFinal, nil)
	})
	defer close(release)
	eng.cfg.NarrationEnabled = true
	eng.WithLLM(narrEngine(s.srv.URL, true).llmClient)
	for i := range 3 {
		inc := lockIncident(t)
		inc.DatabaseName, inc.ID = db, fmt.Sprintf("fc690065-8594-4e11-8413-fa19394e7f2%d", i)
		inc.SignalIDs = []string{fmt.Sprintf("queue_%d", i)}
		if i == 0 {
			inc.Severity = "warning"
		}
		eng.incidents = append(eng.incidents, inc)
		eng.trackFor(inc.ID).notifyDetected = true
	}
	if err := eng.PersistIncidents(ctx, pool); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-entered:
		if n != 3 {
			t.Fatalf("only %d pages sent before first narration", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no narration after dispatch")
	}
	eng.mu.Lock()
	eng.incidents[0].OccurrenceCount = 100
	eng.escalate()
	eng.mu.Unlock()
	if err := eng.PersistIncidents(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if s.calls.Load() != 1 || len(rec.byType("incident_escalated")) != 1 {
		t.Errorf("model workers %d, escalations %d", s.calls.Load(),
			len(rec.byType("incident_escalated")))
	}
}
