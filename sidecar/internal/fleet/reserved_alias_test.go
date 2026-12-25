package fleet

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/store"
)

func TestReservedAliasPublication(t *testing.T) {
	for _, name := range []string{"all", ".", "..", "order details", "x/y"} {
		mgr := NewManager(nil)
		mgr.RegisterInstance(&DatabaseInstance{Name: name})
		if mgr.InstanceCount() != 0 {
			t.Errorf("registered unselectable alias %q", name)
			continue
		}
		old := &DatabaseInstance{Name: "orders", DatabaseID: 5}
		mgr.RegisterInstance(old)
		key := old.RegistrationKey()
		if mgr.UpdateInstanceMetadata("orders", name, config.DatabaseConfig{}, 5, "advisory") {
			t.Fatalf("renamed the running member to %q", name)
		}
		var checked bool
		err := mgr.ReplaceInstance(t.Context(), old.Name, &DatabaseInstance{Name: name},
			func(context.Context, *DatabaseInstance) error {
				checked = true
				return nil
			})
		if !errors.Is(err, ErrInvalidInstance) || checked {
			t.Fatalf("replacement of %q reached health check: %t, %v", name, checked, err)
		}
		err = mgr.WithLifecycle(t.Context(), func(op *LifecycleMutation) error {
			next := &DatabaseInstance{Name: name}
			for _, refusal := range []error{op.ValidateRegistration(name),
				op.PublishRegistration(next), op.PublishReplacement(old.Name, old, next)} {
				if !errors.Is(refusal, ErrInvalidInstance) {
					t.Errorf("published %q: %v", name, refusal)
				}
			}
			return nil
		})
		if err != nil || mgr.InstanceCount() != 1 || mgr.GetInstance("orders") != old ||
			key == "" || key != old.RegistrationKey() {
			t.Fatalf("publication changed after refused alias %q: %v", name, err)
		}
	}
}

func TestReservedAliasVisits(t *testing.T) {
	st := newFakeObserveStore(4)
	for i, name := range []string{"all", ".", ".."} {
		st.members[i].Name = name
		st.dsnErr[i+1] = errors.New("credentials should not be read")
	}
	st.members[3].DatabaseName = "all"
	g := &gradeVisit{}
	var published []string
	s := newTestSweeper(st, g, ObserveOptions{
		Promote: func(r store.DatabaseRecord) bool { return r.ID < 4 },
		Members: func(names []string) { published = names },
	})
	round, err := s.SweepRound(t.Context())
	if len(published) != 1 || published[0] != "obs-4" || round.Promoted != 0 {
		t.Errorf("published or promoted an ambiguous alias: %v", published)
	}
	if err != nil || round.OK != 1 || round.Failed != 3 || g.calls.Load() != 1 {
		t.Fatalf("visit isolation: %+v, %v", round, err)
	}
	for _, id := range []int{1, 2, 3} {
		sw, ok := st.sweep(id)
		if !ok || sw.Status != store.ObserveFailed || !strings.Contains(sw.Error, "alias") ||
			strings.Contains(sw.Error, "credentials") {
			t.Errorf("expected actionable alias refusal before credential access on %d", id)
		}
	}
	if sw, ok := st.sweep(4); !ok || sw.Status != store.ObserveOK || sw.Letter != "B" {
		t.Fatal("legal alias of physical database all did not run")
	}
}
