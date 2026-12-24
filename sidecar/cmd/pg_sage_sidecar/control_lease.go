package main

import (
	"context"
	"errors"
	"time"

	"github.com/pg-sage/sidecar/internal/leader"
)

// During a rolling upgrade, a leader needs both the previous list-based
// lease and the installation lease. Fence writes with the durable lease.
// The elector measures the shared safety interval before either request.
type dualControlLease struct {
	store  leader.Store
	legacy string
}

func (s dualControlLease) Acquire(ctx context.Context, scope, holder string, ttl time.Duration) (
	leader.Lease, bool, error) {
	old, held, err := s.store.Acquire(ctx, s.legacy, holder, ttl)
	if err != nil || !held {
		return old, false, err
	}
	next, held, err := s.store.Acquire(ctx, scope, holder, ttl)
	if err != nil || !held {
		// Do not yield the old lease on a transport error. An in-flight
		// holder still relies on its prior conservative deadline.
		return next, false, err
	}
	return next, true, nil
}

func (s dualControlLease) Release(ctx context.Context, scope, holder string) error {
	return errors.Join(s.store.Release(ctx, scope, holder), s.store.Release(ctx, s.legacy, holder))
}
