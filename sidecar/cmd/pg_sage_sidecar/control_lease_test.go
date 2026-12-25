package main

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/leader"
)

type controlLeaseFixture struct {
	held map[string]string
}

func (s *controlLeaseFixture) Acquire(_ context.Context, scope, owner string,
	ttl time.Duration) (leader.Lease, bool, error) {
	if held := s.held[scope]; held != "" && held != owner {
		return leader.Lease{Holder: held}, false, nil
	}
	s.held[scope] = owner
	return leader.Lease{Holder: owner, Epoch: 1, ExpiresAt: time.Now().Add(ttl)}, true, nil
}

func (s *controlLeaseFixture) Release(_ context.Context, scope, owner string) error {
	if s.held[scope] == owner {
		delete(s.held, scope)
	}
	return nil
}

// The PostgreSQL store serializes competing holders. Here we test the
// additional scope requirements independent of the lease clock.
func TestControlLeaseNeedsBothScopes(t *testing.T) {
	back := &controlLeaseFixture{held: map[string]string{"old": "legacy"}}
	pair := dualControlLease{back, "old"}
	ctx := t.Context()
	if _, ok, _ := pair.Acquire(ctx, "install:one", "a", time.Minute); ok {
		t.Fatal("ignored old leader")
	}
	delete(back.held, "old")
	if _, ok, err := pair.Acquire(ctx, "install:one", "a", time.Minute); err != nil || !ok {
		t.Fatal(err)
	}
	other := dualControlLease{back, "different-list"}
	if _, ok, _ := other.Acquire(ctx, "install:one", "b", time.Minute); ok {
		t.Fatal("two configurations both led")
	}
	if err := pair.Release(ctx, "install:one", "a"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := other.Acquire(ctx, "install:one", "b", time.Minute); !ok {
		t.Fatal("could not transfer")
	}
}
