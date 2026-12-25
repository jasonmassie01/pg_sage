package reach

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const Retry = 5 * time.Second

type Status struct {
	Checked            time.Time
	Since              time.Time
	Recovered          time.Time
	Cause              Cause
	Down, Open, Closed bool
	Failures           uint64
}

type Probe struct {
	mu          sync.Mutex
	s           Status
	consecutive int
}

// Observe separates loss of contact from the longer interrupt threshold.
// A single failed retry during recovery cancels the clean minute.
func (p *Probe) Observe(start, end time.Time, c Cause) Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := &p.s
	// Only the closing observation carries the previous episode's timing.
	// A failure immediately after recovery starts its own debounce.
	if s.Closed {
		*s = Status{Failures: s.Failures}
	}
	s.Checked = end
	if c != "" {
		s.Failures++
		p.consecutive++
		s.Cause = c
		if s.Since.IsZero() {
			s.Since = start
		}
		s.Recovered = time.Time{}
		s.Down = p.consecutive >= 2 || s.Open
		s.Open = s.Open || s.Down && end.Sub(s.Since) >= 20*time.Second
		return *s
	}
	p.consecutive = 0
	s.Down = false
	if s.Open {
		if s.Recovered.IsZero() {
			s.Recovered = end
		}
		if end.Sub(s.Recovered) < time.Minute {
			return *s
		}
		s.Open, s.Closed = false, true
		return *s
	}
	s.Cause = ""
	s.Since = time.Time{}
	s.Recovered = time.Time{}
	return *s
}

func (p *Probe) Last() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.s
}

var watchers sync.Map // *pgxpool.Pool -> *Probe

// Bind associates a live runtime with the same control pool used by
// authentication. A departing runtime cannot erase a newer binding.
func Bind(pool *pgxpool.Pool, p *Probe) func() {
	if pool == nil || p == nil {
		return func() {}
	}
	watchers.Store(pool, p)
	return func() { watchers.CompareAndDelete(pool, p) }
}

func Snapshot(pool *pgxpool.Pool) Status {
	if v, ok := watchers.Load(pool); ok {
		return v.(*Probe).Last()
	}
	return Status{}
}

func attempt(ctx context.Context, query func(context.Context, bool) error) Cause {
	var err error
	for _, fresh := range []bool{false, true} {
		pass, done := context.WithTimeout(ctx, Retry)
		err = query(pass, fresh)
		done()
		if err == nil || ctx.Err() != nil {
			break
		}
	}
	return Classify(err)
}

// A one-connection sibling preserves TLS, role and provider authentication
// callbacks. It never uses the change identity or waits on the read pool.
func read(ctx context.Context, pool *pgxpool.Pool, fresh bool) error {
	if fresh {
		cfg := pool.Config()
		cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0
		sibling, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			return err
		}
		defer sibling.Close()
		pool = sibling
	}
	var answer int
	return pool.QueryRow(ctx, "/* pg_sage reach v1 */ SELECT 1").Scan(&answer)
}

func (p *Probe) Run(ctx context.Context, pool *pgxpool.Pool, observe func(Status)) {
	if pool == nil {
		return
	}
	defer Bind(pool, p)()
	check := func(ctx context.Context, fresh bool) error { return read(ctx, pool, fresh) }
	for ctx.Err() == nil {
		start := time.Now().UTC()
		c := attempt(ctx, check)
		if ctx.Err() != nil {
			return
		}
		s := p.Observe(start, time.Now().UTC(), c)
		observe(s)
		delay := 15 * time.Second
		if c != "" || s.Open {
			delay = Retry
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// Resume an open episode recovered from the authenticated delivery journal.
// No stale observation decides the outcome of the next probe.
func Resume(since time.Time, c Cause) *Probe {
	if since.IsZero() {
		return new(Probe)
	}
	return &Probe{s: Status{Since: since, Cause: c, Open: true, Down: true}}
}

// Restore lets an already running control probe adopt a sealed open
// episode once its dispatcher has finished initializing.
func (p *Probe) Restore(since time.Time, c Cause) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.s.Open || since.IsZero() {
		return
	}
	p.s.Open = true
	p.s.Since = since
	p.s.Cause = c
	p.s.Recovered = time.Time{}
}
