package fleet

import (
	"encoding/hex"
	"sync"
	"testing"
	"time"
)

// Registration identity belongs to a publication, even without a working pool.
// No SQL is involved. The HTTP decision tests exercise actual database writes.
func TestRegistrationKey(t *testing.T) {
	m := NewManager(nil)
	stamp := time.Unix(1730000000, 0)
	inst := &DatabaseInstance{Name: "orders", DatabaseID: 4, RegisteredAt: stamp}
	if (*DatabaseInstance)(nil).RegistrationKey() != "" || inst.RegistrationKey() != "" {
		t.Fatal("unpublished instance has an identity")
	}
	m.RegisterInstance(inst)
	first := inst.RegistrationKey()
	if key, err := hex.DecodeString(first); err != nil || len(key) != 32 {
		t.Fatal("expected an opaque 32-byte registration key")
	}
	view := m.ReadView(map[string]bool{inst.Name: true})
	if view.GetInstance(inst.Name).RegistrationKey() != first {
		t.Fatal("reader and writer disagree on the same publication")
	}
	m.RegisterInstance(inst)
	second := inst.RegistrationKey()
	if second == first || second == "" || !inst.RegisteredAt.Equal(stamp) {
		t.Fatal("republication reused a key or altered the health timestamp")
	}
	next := &DatabaseInstance{Name: inst.Name, DatabaseID: inst.DatabaseID, RegisteredAt: stamp}
	m.RegisterInstance(next)
	if key := next.RegistrationKey(); key == "" || key == second || key == first {
		t.Fatal("a new runtime inherited the old registration")
	}
}

func TestRegistrationKeyConcurrentPublication(t *testing.T) {
	m := NewManager(nil)
	inst := &DatabaseInstance{Name: "orders"}
	m.RegisterInstance(inst)
	first := inst.RegistrationKey()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				if key, err := hex.DecodeString(inst.RegistrationKey()); err != nil || len(key) != 32 {
					t.Error("reader observed a partial registration")
					return
				}
			}
		})
	}
	for range 20 {
		m.RegisterInstance(inst)
	}
	wg.Wait()
	if inst.RegistrationKey() == first {
		t.Fatal("reader retained stale registration")
	}
}
