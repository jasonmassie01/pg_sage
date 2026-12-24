package notify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Reserve is the small outage-only path. No cards, approvals or weekly
// content can be delivered this way. A delivery is retained until the
// usual journal accepts it, independently of retries of the message.
type Reserve struct {
	dispatch *Dispatcher
	files    localBook
	mu       sync.Mutex
	flush    sync.Mutex
	routes   routeSnapshot
	epoch    uint64
	state    reserveState
	wake     chan struct{}
}

type routeSnapshot struct {
	Leader *bool
	Saved  time.Time
	URL    string
	Events map[string][]Channel
}

type reserveState struct {
	Messages map[string]*pendingPage
	Journal  []Delivery
}

type pendingPage struct {
	Channel  int
	Event    Event
	At       time.Time
	Attempts int
	Opened   bool
	sending  bool
}

func (d *Dispatcher) InstallReserve(dir, pass, scope string) (*Reserve, error) {
	files, err := openLocalBook(dir, pass, scope)
	if err != nil {
		return nil, err
	}
	b := &Reserve{dispatch: d, files: files, wake: make(chan struct{}, 1), epoch: routeEpoch.Load()}
	if err = files.load("routes.json", &b.routes); err != nil {
		return nil, err
	}
	if err = files.load("open.json", &b.state); err != nil {
		return nil, err
	}
	if b.state.Messages == nil {
		b.state.Messages = make(map[string]*pendingPage)
	}
	d.reserve = b
	return b, nil
}

func (b *Reserve) Age(now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.routes.Saved.IsZero() {
		return -1
	}
	return max(0, now.Sub(b.routes.Saved))
}

func (b *Reserve) Refresh(ctx context.Context) error {
	epoch := routeEpoch.Load()
	snapshot := routeSnapshot{Saved: time.Now().UTC(), URL: b.dispatch.address(),
		Events: make(map[string][]Channel)}
	for _, kind := range []string{"incident_detected", "incident_escalated", "finding_opened",
		"finding_critical", "action_failed", "custodian_escalation"} {
		rules, err := b.dispatch.transitionRoutes(ctx, Event{Type: kind, Severity: "critical"})
		if err != nil {
			return fmt.Errorf("load routes for %s: %w", kind, err)
		}
		for _, rule := range rules {
			ch, err := b.dispatch.loadChannel(ctx, rule.ChannelID)
			if err != nil {
				return err
			}
			if ch != nil && ch.Enabled && b.dispatch.senders[ch.Type] != nil {
				snapshot.Events[kind] = append(snapshot.Events[kind], *ch)
			}
		}
	}
	if epoch != routeEpoch.Load() {
		return errors.New("notification settings changed during refresh")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	snapshot.Leader = b.routes.Leader
	b.routes = snapshot
	b.epoch = epoch
	return b.files.save("routes.json", snapshot)
}

func (b *Reserve) durable() {
	if len(b.state.Messages) == 0 && len(b.state.Journal) == 0 {
		if b.files.keys != nil {
			err := os.Remove(filepath.Join(b.files.dir, "open.json"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				b.dispatch.logFn("WARN", "Could not remove the recovered outage record")
			}
		}
		return
	}
	if err := b.files.save("open.json", b.state); err != nil {
		b.dispatch.logFn("WARN", "Outage delivery is retained in memory only")
	}
}

func routeKey(e Event, id int) string {
	return fmt.Sprintf("%q/%q/%d", eventDatabase(e), EventDedupKey(e), id)
}

func (b *Reserve) exists(e Event, id int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state.Messages[routeKey(e, id)] != nil
}

func (b *Reserve) QueueNotice(e Event, only map[int]bool) bool {
	// The sealed snapshot was computed only for critical openings. Reusing
	// it for any other severity would bypass the rule's minimum severity.
	if b == nil || e.Card != nil || (!e.Resolve && e.Severity != "critical") ||
		eventDatabase(e) == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.epoch != routeEpoch.Load() {
		return false
	}
	hit := false
	if e.Resolve {
		hit = b.closeRoutes(e, only)
	} else {
		for _, ch := range b.routes.Events[e.Type] {
			if (only != nil && !only[ch.ID]) || e.SkipChannels[ch.ID] {
				continue
			}
			if _, ok := channelEvent(ch, e); !ok {
				continue
			}
			k := routeKey(e, ch.ID)
			if b.state.Messages[k] == nil {
				b.state.Messages[k] = &pendingPage{Channel: ch.ID, Event: e}
			}
			hit = true
		}
	}
	if hit {
		b.durable()
		select {
		case b.wake <- struct{}{}:
		default:
		}
	}
	return hit
}

func (b *Reserve) closeRoutes(e Event, only map[int]bool) bool {
	hit := false
	for k, p := range b.state.Messages {
		if k != routeKey(e, p.Channel) || (only != nil && !only[p.Channel]) {
			continue
		}
		hit = true
		if !p.Opened && !p.sending {
			delete(b.state.Messages, k)
			continue
		}
		p.Event = e
		p.At = time.Time{}
		p.Attempts = 0
	}
	return hit
}

// A disabled channel or a changed database scope is always re-evaluated
// before a retry, including when an offline page is being closed.
func (b *Reserve) destination(p *pendingPage) (Channel, bool) {
	for kind, list := range b.routes.Events {
		if !p.Event.Resolve && kind != p.Event.Type {
			continue
		}
		for _, ch := range list {
			if ch.ID == p.Channel && ch.Enabled {
				_, ok := channelEvent(ch, p.Event)
				return ch, ok
			}
		}
	}
	return Channel{}, false
}

// PendingReach lets a restarted monitor confirm recovery of a page sent
// through the sealed route book before it was restarted.
func (d *Dispatcher) PendingReach(db string) (Event, bool) {
	if d == nil || d.reserve == nil {
		return Event{}, false
	}
	b := d.reserve
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.state.Messages {
		e := p.Event
		if !e.Resolve && (e.DedupKey == "database_unreachable:"+db && eventDatabase(e) == db ||
			slices.Contains(ReachNames(e), db)) {
			return e, true
		}
	}
	return Event{}, false
}

// QueueEmergency is restricted to critical, database-scoped events. A caller
// must keep the same incident identity when durable persistence resumes.
func (d *Dispatcher) QueueEmergency(e Event) bool {
	return d != nil && d.reserve.QueueNotice(e, nil)
}

// RememberLeader persists only a confirmed ownership transition. A restart
// during a control outage cannot elect a new sender from stale settings.
func (b *Reserve) RememberLeader(leader bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.routes.Leader != nil && *b.routes.Leader == leader {
		return
	}
	b.routes.Leader = &leader
	if !b.routes.Saved.IsZero() {
		if err := b.files.save("routes.json", b.routes); err != nil {
			b.dispatch.logFn("WARN", "Could not save the emergency sender's lease state")
		}
	}
}

func (b *Reserve) WasLeader() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.routes.Leader != nil && *b.routes.Leader
}
