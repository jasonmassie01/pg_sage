package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pg-sage/sidecar/internal/fleet"
)

// EventType enumerates the resource changes the SSE broker can publish.
// Clients subscribe to a single stream and filter client-side by type.
type EventType string

const (
	EventFindings  EventType = "findings"
	EventActions   EventType = "actions"
	EventHealth    EventType = "health"
	EventReview    EventType = "review"
	EventHeartbeat EventType = "heartbeat"
	// EventDecisions follows every successful API write (a person's
	// decision among them) so in-process waiters (MCP wait_for_decision,
	// mcp-01b) re-read at once. The dashboard stream never shows it.
	EventDecisions EventType = "decisions"
)

// Event is the envelope sent to every subscriber.
type Event struct {
	Type     EventType `json:"type"`
	Database string    `json:"database,omitempty"`
	Payload  any       `json:"payload,omitempty"`
	Ts       time.Time `json:"ts"`
}

// EventBroker fans out resource-change events to any number of SSE
// subscribers. Subscribers are per-client buffered channels; a slow
// subscriber is dropped on overflow rather than stalling the broker.
type EventBroker struct {
	mu          sync.RWMutex
	subscribers map[chan Event]struct{}
	stopped     bool // guarded by mu: Stop closed every subscription
	started     atomic.Bool
	stopCh      chan struct{}
}

// NewEventBroker constructs an unstarted broker. Call Start to begin
// background polling.
func NewEventBroker() *EventBroker {
	return &EventBroker{
		subscribers: make(map[chan Event]struct{}),
		stopCh:      make(chan struct{}),
	}
}

// Subscribe registers a new listener. The returned cancel function
// drops the subscription and closes the channel. After Stop the channel
// is closed at once, so no listener waits on a stopped broker.
func (b *EventBroker) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		close(ch)
		return ch, func() {}
	}
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subscribers[ch]; ok {
			delete(b.subscribers, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// Publish fans an event out to all current subscribers. Non-blocking:
// a full channel causes the event to be dropped for that subscriber.
func (b *EventBroker) Publish(evt Event) {
	if evt.Ts.IsZero() {
		evt.Ts = time.Now().UTC()
	}
	b.mu.RLock()
	for ch := range b.subscribers {
		select {
		case ch <- evt:
		default:
			// slow subscriber; drop.
		}
	}
	b.mu.RUnlock()
}

// SubscriberCount returns the current number of active subscribers.
// Primarily used by tests.
func (b *EventBroker) SubscriberCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subscribers)
}

// Start kicks off the polling + heartbeat goroutines.
// pollInterval governs how often the broker reads the change counters of
// the findings, action and health tables (only while a dashboard is
// subscribed). heartbeatInterval governs the cadence of
// keep-alive frames sent to idle subscribers so proxies don't time
// the connection out.
func (b *EventBroker) Start(
	ctx context.Context,
	mgr *fleet.DatabaseManager,
	pollInterval, heartbeatInterval time.Duration,
) {
	if !b.started.CompareAndSwap(false, true) {
		return
	}
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	if heartbeatInterval <= 0 {
		heartbeatInterval = 15 * time.Second
	}
	go b.pollLoop(ctx, mgr, pollInterval)
	go b.heartbeatLoop(ctx, heartbeatInterval)
}

// Stop ends the loops and closes every subscription. It is safe to call
// multiple times.
func (b *EventBroker) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case <-b.stopCh:
	default:
		close(b.stopCh)
	}
	b.stopped = true
	for ch := range b.subscribers {
		delete(b.subscribers, ch)
		close(ch)
	}
}

func (b *EventBroker) heartbeatLoop(
	ctx context.Context, interval time.Duration,
) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			b.Stop() // the process is shutting down: release every listener
			return
		case <-b.stopCh:
			return
		case <-t.C:
			b.Publish(Event{Type: EventHeartbeat})
		}
	}
}

// eventsHandler streams SSE frames from the broker. Uses
// response flushing rather than buffering so events reach
// the client within the poll cadence.
func eventsHandler(b *EventBroker) http.HandlerFunc {
	// Finish normally before the server's 60-second write timeout or the
	// Apps proxy timeout resets the stream. EventSource reconnects using
	// the existing retry hint and rechecks authentication on that request.
	return eventsHandlerWithLifetime(b, 45*time.Second)
}

func eventsHandlerWithLifetime(b *EventBroker, lifetime time.Duration) http.HandlerFunc {
	if lifetime <= 0 {
		lifetime = 45 * time.Second
	}
	return func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			deny(w, "streaming not supported",
				http.StatusInternalServerError)
			return
		}
		// Authentication may have consumed part of the server's absolute
		// write deadline. Give this stream its own bounded close margin;
		// never remove the global timeout or leave a blocked write unbounded.
		deadline := time.Now().Add(lifetime + 5*time.Second)
		err := http.NewResponseController(w).SetWriteDeadline(deadline)
		if err != nil && !errors.Is(err, http.ErrNotSupported) {
			deny(w, "streaming temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		timer := time.NewTimer(lifetime)
		defer timer.Stop()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		// Greet with a retry hint so the
		// client's EventSource fires onopen quickly.
		if _, err := fmt.Fprint(w, "retry: 3000\n\n"); err != nil {
			return
		}
		flusher.Flush()

		b.streamVisibleEvents(w, r, flusher, timer.C)
	}
}

// writeEventFrame writes one SSE frame; false when the client is gone. An
// event that cannot be encoded is skipped.
func writeEventFrame(w io.Writer, evt Event) bool {
	data, err := json.Marshal(evt)
	if err != nil {
		return true
	}
	// "event:" lets client code dispatch per type if it prefers
	// addEventListener over onmessage.
	if _, err := fmt.Fprintf(w, "event: %s\n", evt.Type); err != nil {
		return false
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", data)
	return err == nil
}

// fleetWideEventTypes are the event types with no per-database payload; a
// scoped stream passes them only when they name no database.
var fleetWideEventTypes = map[EventType]bool{EventHeartbeat: true}

// eventVisible reports whether a stream may deliver evt (apiauth-08b): an
// unscoped stream gets everything; a scoped one gets its visible
// databases' events and the fleet-wide types that name no database.
func eventVisible(evt Event, visible map[string]bool, scoped bool) bool {
	if !scoped {
		return true
	}
	if evt.Database != "" {
		return visible[evt.Database]
	}
	return fleetWideEventTypes[evt.Type]
}

func (b *EventBroker) streamVisibleEvents(w http.ResponseWriter, r *http.Request,
	flusher http.Flusher, expires <-chan time.Time) {
	// A scoped caller's visible databases are read once, at connect
	// (apiauth-08b): a revoked grant applies at the next reconnect,
	// at most one lifetime later.
	visible, scoped := visibleDatabasesFrom(r.Context())
	ch, cancel := b.Subscribe()
	defer cancel()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-expires:
			return
		case evt, open := <-ch:
			if !open {
				return
			}
			if evt.Type == EventDecisions || !eventVisible(evt, visible, scoped) {
				continue
			}
			if !writeEventFrame(w, evt) {
				return
			}
			flusher.Flush()
		}
	}
}
