package agentguard

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/mcptoken"
)

func TestConnectAgentRollsBackAndLimitsScope(t *testing.T) {
	pool := livePool(t)
	ctx := context.Background()
	s := NewStore(pool)
	who := createUser(t, pool, "admin")
	name := uniqName("editor")
	req := ConnectRequest{Name: name, Databases: []string{"orders"}, CreatedBy: "admin",
		Audit:    Audit{ActorUserID: who, SourceIP: "203.0.113.9"},
		Toolsets: []string{"core", "unknown"}}
	if _, _, err := s.Connect(ctx, req); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.GetByName(ctx, name); !errors.Is(err, ErrNotFound) {
		t.Fatal("partial creation", err)
	}
	req.Toolsets = []string{"core", "ask"}
	type outcome struct {
		agent Principal
		key   mcptoken.Token
		err   error
	}
	results := make(chan outcome, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, k, e := s.Connect(ctx, req)
			results <- outcome{a, k, e}
		}()
	}
	wg.Wait()
	close(results)
	n := 0
	for o := range results {
		if errors.Is(o.err, ErrDuplicateName) {
			continue
		}
		if o.err != nil {
			t.Fatal(o.err)
		}
		n++
		a, k := o.agent, o.key
		if a.Profile != "readonly-analyst" || a.SponsorUserID == nil || *a.SponsorUserID != who ||
			k.Secret == "" || a.ID != k.PrincipalID || !slices.Equal(k.Databases, req.Databases) ||
			!slices.Equal(k.Scopes, []string{"read", "propose"}) || !slices.Equal(k.Toolsets, req.Toolsets) {
			t.Fatal("incorrect owner, principal, or key authority")
		}
	}
	if n != 1 {
		t.Fatalf("got %d creators", n)
	}
}
