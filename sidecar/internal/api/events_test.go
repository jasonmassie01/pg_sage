package api

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestEventBrokerPublishFansOut(t *testing.T) {
	b := NewEventBroker()
	c1, cancel1 := b.Subscribe()
	defer cancel1()
	c2, cancel2 := b.Subscribe()
	defer cancel2()

	if got := b.SubscriberCount(); got != 2 {
		t.Fatalf("SubscriberCount = %d, want 2", got)
	}

	evt := Event{Type: EventFindings, Database: "main"}
	b.Publish(evt)

	for i, ch := range []<-chan Event{c1, c2} {
		select {
		case got := <-ch:
			if got.Type != EventFindings {
				t.Errorf("sub %d type = %q, want %q",
					i, got.Type, EventFindings)
			}
			if got.Database != "main" {
				t.Errorf("sub %d database = %q, want %q",
					i, got.Database, "main")
			}
			if got.Ts.IsZero() {
				t.Errorf("sub %d Ts is zero — Publish should stamp it",
					i)
			}
		case <-time.After(500 * time.Millisecond):
			t.Errorf("sub %d: no event received within 500ms", i)
		}
	}
}

func TestEventBrokerSubscribeCancelRemoves(t *testing.T) {
	b := NewEventBroker()
	_, cancel := b.Subscribe()
	if got := b.SubscriberCount(); got != 1 {
		t.Fatalf("after subscribe: count = %d, want 1", got)
	}
	cancel()
	if got := b.SubscriberCount(); got != 0 {
		t.Fatalf("after cancel: count = %d, want 0", got)
	}
	// Second cancel must be a no-op (not double-close).
	cancel()
	if got := b.SubscriberCount(); got != 0 {
		t.Fatalf("after double-cancel: count = %d, want 0", got)
	}
}

func TestEventBrokerPublishDropsSlowSubscriber(t *testing.T) {
	b := NewEventBroker()
	_, cancel := b.Subscribe()
	defer cancel()

	// Channel buffer is 32; publish 100 events without reading.
	// The broker must never block.
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			b.Publish(Event{Type: EventFindings})
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatalf("Publish blocked on a slow subscriber — broker stalled")
	}
}

func TestEventBrokerStartIdempotent(t *testing.T) {
	b := NewEventBroker()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// First Start should set the flag; subsequent calls are no-ops.
	b.Start(ctx, nil, 10*time.Millisecond, 10*time.Millisecond)
	if !b.started.Load() {
		t.Fatal("started flag not set after first Start")
	}
	b.Start(ctx, nil, 10*time.Millisecond, 10*time.Millisecond)
	// No panic / goroutine leak is the assertion here.
	b.Stop()
	// Stop twice is safe.
	b.Stop()
}

// With no subscriber, pool or manager, a poll is a no-op.
func TestEventBrokerPollOnceNilManagerIsSafe(t *testing.T) {
	b := NewEventBroker()
	require.NotPanics(t, func() {
		b.pollOnce(context.Background(), nil, map[string]map[EventType]lastSeen{})
	})
}

func TestEventBrokerPollOncePublishesActionQueueChanges(t *testing.T) {
	// Cleanup DELETEs in a shared fixture can publish their findings
	// statistics after the baseline poll, ahead of this action.
	pool, ctx := auditPool(t, "queue_event"), t.Context()
	mgr := phase2MgrWithPool(pool)

	b := NewEventBroker()
	ch, cancel := b.Subscribe()
	defer cancel()

	state := map[string]map[EventType]lastSeen{}
	b.pollOnce(ctx, mgr, state)
	assertNoEvent(t, ch)

	require.Equal(t, lastSeen{}, state["testdb"][EventFindings])
	require.Equal(t, lastSeen{}, state["testdb"][EventActions])
	var id int64
	err := pool.QueryRow(ctx,
		`INSERT INTO sage.action_queue
		 (finding_id, proposed_sql, action_risk)
		 VALUES (42, 'CREATE INDEX idx_sse_queue ON t (c)', 'safe') RETURNING id`).Scan(&id)
	if err != nil {
		t.Fatalf("insert queued action: %v", err)
	}

	b.pollOnce(ctx, mgr, state)

	select {
	case evt := <-ch:
		require.Positive(t, id)
		require.Equal(t, id, state["testdb"][EventActions].maxID)
		require.Equal(t, lastSeen{}, state["testdb"][EventFindings])
		payload, ok := evt.Payload.(map[string]any)
		require.True(t, ok)
		require.Equal(t, id, payload["max_id"])
		if evt.Type != EventActions {
			t.Fatalf("event type = %q, want %q",
				evt.Type, EventActions)
		}
		if evt.Database != "testdb" {
			t.Fatalf("event database = %q, want testdb",
				evt.Database)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("no actions event after action_queue change")
	}
}

func TestEventBrokerHeartbeatLoopStopsOnCtx(t *testing.T) {
	b := NewEventBroker()
	ctx, cancel := context.WithCancel(context.Background())
	ch, sub := b.Subscribe()
	defer sub()

	done := make(chan struct{})
	go func() {
		b.heartbeatLoop(ctx, 20*time.Millisecond)
		close(done)
	}()

	// Confirm at least one heartbeat lands.
	select {
	case evt := <-ch:
		if evt.Type != EventHeartbeat {
			t.Fatalf("first event type = %q, want heartbeat", evt.Type)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("no heartbeat within 500ms")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("heartbeatLoop did not exit after ctx cancel")
	}
}

func TestEventBrokerPublishStampsTimestamp(t *testing.T) {
	b := NewEventBroker()
	ch, cancel := b.Subscribe()
	defer cancel()

	before := time.Now().UTC()
	b.Publish(Event{Type: EventActions}) // no Ts set
	evt := <-ch
	after := time.Now().UTC()

	if evt.Ts.Before(before) || evt.Ts.After(after.Add(time.Second)) {
		t.Fatalf("Ts = %v, want between %v and %v",
			evt.Ts, before, after)
	}
}

func TestEventBrokerPublishPreservesExplicitTimestamp(t *testing.T) {
	b := NewEventBroker()
	ch, cancel := b.Subscribe()
	defer cancel()

	explicit := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	b.Publish(Event{Type: EventHealth, Ts: explicit})
	evt := <-ch
	if !evt.Ts.Equal(explicit) {
		t.Fatalf("Ts = %v, want %v (explicit, not overwritten)",
			evt.Ts, explicit)
	}
}

func TestEventsHandlerStreamsSubscribedEvent(t *testing.T) {
	b := NewEventBroker()
	h := eventsHandler(b)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil)
	ctx, cancelReq := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := &syncRecorder{rec: httptest.NewRecorder()}

	// Run handler in a goroutine; stream stays open until we cancel.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		h(rec, req)
	}()

	// Give the handler a moment to register its subscriber.
	if !waitFor(5*time.Second, func() bool { return b.SubscriberCount() > 0 }) {
		cancelReq()
		wg.Wait()
		t.Fatal("handler never subscribed")
	}

	// The request ends once the frame is written: cancelling after a fixed
	// pause raced the handler's select, which picks at random between a
	// done context and a pending event when both are ready.
	b.Publish(Event{Type: EventFindings, Database: "primary"})
	waitFor(10*time.Second, func() bool {
		return strings.Contains(rec.body(), "event: findings")
	})
	cancelReq()
	wg.Wait()

	body := rec.body()
	if !strings.HasPrefix(body, "retry: 3000") {
		t.Errorf("stream did not begin with retry hint; got: %q",
			firstLine(body))
	}
	if !strings.Contains(body, "event: findings") {
		t.Errorf("stream missing event: findings frame; got: %s", body)
	}
	if !strings.Contains(body, `"database":"primary"`) {
		t.Errorf("stream missing payload database; got: %s", body)
	}
	assertEventStreamHeaders(t, rec.Header())
}

func TestEventsHandlerHTTP2LifetimeClosesCleanlyAndReconnects(t *testing.T) {
	b := NewEventBroker()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Start(ctx, nil, time.Hour, time.Millisecond)
	defer b.Stop()
	server := httptest.NewUnstartedServer(eventsHandlerWithLifetime(b, 20*time.Millisecond))
	server.EnableHTTP2 = true
	server.Config.WriteTimeout = 80 * time.Millisecond
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 2 * time.Second
	// A clean end preserves EventSource's normal retry/reconnect contract;
	// each replacement stream must subscribe and clean up independently.
	for attempt := 0; attempt < 2; attempt++ {
		response, err := client.Get(server.URL + "/api/v1/events")
		if err != nil {
			t.Fatalf("stream %d open: %v", attempt, err)
		}
		if response.ProtoMajor != 2 || response.StatusCode != http.StatusOK {
			response.Body.Close()
			t.Fatalf("stream protocol/status = %s/%d", response.Proto, response.StatusCode)
		}
		assertEventStreamHeaders(t, response.Header)
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatalf("stream %d ended with transport error instead of clean EOF: %v", attempt, err)
		}
		if !strings.HasPrefix(string(body), "retry: 3000\n\n") || !strings.Contains(string(body), "event: heartbeat\n") {
			t.Fatalf("stream %d lost retry/heartbeat frames: %q", attempt, body)
		}
		if got := b.SubscriberCount(); got != 0 {
			t.Fatalf("stream %d retained %d subscriptions after EOF", attempt, got)
		}
	}
}

func TestEventsHandlerLifetimeUnsubscribesWhileRequestRemainsOpen(t *testing.T) {
	b := NewEventBroker()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil)
	rec := &syncRecorder{rec: httptest.NewRecorder()}
	done := make(chan struct{})
	go func() {
		eventsHandlerWithLifetime(b, 20*time.Millisecond)(rec, req)
		close(done)
	}()
	if !waitFor(time.Second, func() bool { return b.SubscriberCount() == 1 }) {
		t.Fatal("stream never subscribed")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stream did not return at its lifetime")
	}
	if req.Context().Err() != nil || b.SubscriberCount() != 0 {
		t.Fatalf("stream did not independently clean up: request=%v subscribers=%d", req.Context().Err(), b.SubscriberCount())
	}
}

func TestEventsHandlerHTTP2CloseMarginSurvivesPriorAuthWork(t *testing.T) {
	b := NewEventBroker()
	handler := eventsHandlerWithLifetime(b, 60*time.Millisecond)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate account lookup consuming half of the server's absolute
		// timeout before the stream starts. Without reanchoring a bounded
		// deadline, the stream would be reset before its clean close.
		time.Sleep(40 * time.Millisecond)
		handler(w, r)
	}))
	server.EnableHTTP2 = true
	server.Config.WriteTimeout = 80 * time.Millisecond
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 2 * time.Second
	response, err := client.Get(server.URL + "/api/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.ProtoMajor != 2 {
		t.Fatalf("wanted HTTP/2, got %s", response.Proto)
	}
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatalf("prior account lookup consumed stream's close margin: %v", err)
	}
	if b.SubscriberCount() != 0 {
		t.Fatal("stream retained its subscription after clean EOF")
	}
}

func assertEventStreamHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if ct := h.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}
	if cc := h.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", cc)
	}
}

// waitFor polls cond every 5 ms until it holds or timeout passes.
func waitFor(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// syncRecorder is an httptest.ResponseRecorder the test can read while
// the handler streams into it.
type syncRecorder struct {
	mu  sync.Mutex
	rec *httptest.ResponseRecorder
}

func (r *syncRecorder) Header() http.Header {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Header()
}

func (r *syncRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Write(p)
}

func (r *syncRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rec.WriteHeader(code)
}

func (r *syncRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rec.Flush()
}

func (r *syncRecorder) body() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.Body.String()
}

func firstLine(s string) string {
	sc := bufio.NewScanner(strings.NewReader(s))
	if sc.Scan() {
		return sc.Text()
	}
	return ""
}

func assertNoEvent(t *testing.T, ch <-chan Event) {
	t.Helper()
	select {
	case evt := <-ch:
		t.Fatalf("unexpected baseline event: %+v", evt)
	case <-time.After(50 * time.Millisecond):
	}
}
