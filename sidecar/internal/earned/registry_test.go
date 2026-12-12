package earned

import (
	"fmt"
	"sync"
	"testing"
)

// The registry maps fleet database names to their ledger (shared when
// the databases share a control database) and their per-database limiter.

func TestRegistryRegistersLooksUpAndRemoves(t *testing.T) {
	r := NewRegistry(true)
	if !r.Enforced() || len(r.Databases()) != 0 {
		t.Fatalf("new registry: enforced=%v dbs=%v", r.Enforced(), r.Databases())
	}
	svc := &Service{}
	r.Register("orders", RegistryEntry{Service: svc})
	r.Register("billing", RegistryEntry{Service: svc})
	if got := r.Databases(); len(got) != 2 || got[0] != "billing" || got[1] != "orders" {
		t.Fatalf("databases = %v, want sorted", got)
	}
	e, ok := r.Lookup("orders")
	if !ok || e.Service != svc {
		t.Fatalf("lookup = %+v %v", e, ok)
	}
	r.Remove("orders", RegistryEntry{Service: svc})
	if _, ok := r.Lookup("orders"); ok {
		t.Fatal("removed database still resolves")
	}
	if _, ok := r.Lookup(""); ok {
		t.Fatal("empty name resolves")
	}
	if NewRegistry(false).Enforced() {
		t.Fatal("enforcement flag lost")
	}
}

// v2.6.0 web-e2e-full: editing a managed database's connection replaces
// its runtime. The new runtime registers before the old one stops, under
// the same name and often the same shared ledger; the old runtime's Remove
// unbound the new entry, so GET /api/v1/trust?database= answered 404.
func TestRegistryRemoveKeepsAReplacement(t *testing.T) {
	r := NewRegistry(true)
	svc := &Service{}
	old := RegistryEntry{Service: svc, Limiter: &Limiter{}}
	replacement := RegistryEntry{Service: svc, Limiter: &Limiter{}}
	r.Register("orders", old)
	r.Register("orders", replacement)
	r.Remove("orders", old)
	if e, ok := r.Lookup("orders"); !ok || e != replacement {
		t.Fatalf("after the old runtime stopped: lookup = %+v %v, want the replacement", e, ok)
	}
	r.Remove("missing", old)
	r.Remove("orders", replacement)
	if _, ok := r.Lookup("orders"); ok {
		t.Fatal("the replacement still resolves after its own Remove")
	}
}

func TestRegistryIgnoresIncompleteEntries(t *testing.T) {
	r := NewRegistry(true)
	r.Register("orders", RegistryEntry{})
	r.Register("", RegistryEntry{Service: &Service{}})
	if len(r.Databases()) != 0 {
		t.Fatalf("incomplete entries registered: %v", r.Databases())
	}
}

func TestRegistryConcurrentAccess(t *testing.T) {
	r := NewRegistry(true)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("db%d", i)
			r.Register(name, RegistryEntry{Service: &Service{}})
			r.Lookup(name)
			r.Databases()
		}(i)
	}
	wg.Wait()
	if len(r.Databases()) != 16 {
		t.Fatalf("databases = %d", len(r.Databases()))
	}
}
