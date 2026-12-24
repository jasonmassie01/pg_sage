// Package supervise schedules database work against the lifetime of a server.
// Repeated polls coalesce while one generation is connecting or preparing.
package supervise

import (
	"context"
	"sync"
)

type Group struct {
	ctx      context.Context
	slots    chan struct{}
	run      func(context.Context, int)
	mu       sync.Mutex
	draining bool
	cancel   map[int]context.CancelFunc
	workers  sync.WaitGroup
}

func New(ctx context.Context, parallel int, run func(context.Context, int)) *Group {
	return &Group{ctx: ctx, slots: make(chan struct{}, max(1, parallel)), run: run,
		cancel: make(map[int]context.CancelFunc)}
}

func (g *Group) Submit(id int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id <= 0 || g.draining || g.ctx.Err() != nil || g.cancel[id] != nil {
		return false
	}
	ctx, cancel := context.WithCancel(g.ctx)
	g.cancel[id] = cancel
	g.workers.Add(1)
	go func() {
		defer g.workers.Done()
		defer cancel()
		defer func() {
			g.mu.Lock()
			delete(g.cancel, id)
			g.mu.Unlock()
		}()
		select {
		case <-ctx.Done():
			return
		case g.slots <- struct{}{}:
		}
		defer func() { <-g.slots }()
		if ctx.Err() == nil {
			g.run(ctx, id)
		}
	}()
	return true
}

// Stop cancels both running and pending work. The reservation remains until
// cleanup completes, so siblings never share workers for the same database.
func (g *Group) Stop(id int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if cancel := g.cancel[id]; cancel != nil {
		cancel()
	}
}

// Wait closes admission under the same lock as Submit, then drains the workers.
func (g *Group) Wait() {
	g.mu.Lock()
	g.draining = true
	g.mu.Unlock()
	g.workers.Wait()
}
