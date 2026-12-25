package checkup

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

type Run struct {
	ID      string    `json:"id,omitempty"`
	Running bool      `json:"running"`
	Failed  bool      `json:"failed,omitempty"`
	Started time.Time `json:"started_at"`
}

// Runs belongs to the router. Key by registration, not just display name.
type Runs struct {
	mu   sync.Mutex
	jobs map[string]Run
}

func (s *Runs) Latest(key string) Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jobs[key]
}

func (s *Runs) Start(key string, now time.Time, work func(context.Context) error) Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.jobs[key]; ok && (r.Running || now.Sub(r.Started) < time.Minute) {
		return r
	}
	if s.jobs == nil {
		s.jobs = map[string]Run{}
	}
	for k, r := range s.jobs {
		if !r.Running && now.Sub(r.Started) > 24*time.Hour {
			delete(s.jobs, k)
		}
	}
	r := Run{ID: uuid.NewString(), Started: now, Running: true}
	s.jobs[key] = r
	go func(job Run) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		err := work(ctx)
		if err != nil {
			slog.Warn("check-up could not finish", "run", job.ID, "error", err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		job.Running = false
		job.Failed = err != nil
		s.jobs[key] = job
	}(r)
	return r
}
