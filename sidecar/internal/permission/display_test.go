package permission

import (
	"sync"
	"testing"
)

func TestDisplayedPermissionKeepsNewestRegistrationChoice(t *testing.T) {
	t.Parallel()
	var none *Store
	a, b := &Store{name: "alpha"}, &Store{name: "bravo"}
	for _, s := range []*Store{a, b, none} {
		if got := s.Display(); got.Level != Watch || got.Version != 0 {
			t.Fatalf("unread: %v", got)
		}
	}
	var writers sync.WaitGroup
	for n := int64(1); n <= 50; n++ {
		writers.Go(func() {
			l := ActFor
			if n == 50 {
				l = AskMe
			}
			a.remember(Record{Database: "alpha", Level: l, Version: n, Source: "settings"})
		})
	}
	writers.Wait()
	a.remember(Record{Database: "bravo", Level: ActFor, Version: 51})
	a.remember(Record{Database: "alpha", Level: "bad", Version: 51})
	got := a.Display()
	if got.Level != AskMe || got.Version != 50 || got.Source != "settings" || b.Display().Level != Watch {
		t.Fatalf("selection leaked or moved backward: %v / %v", got, b.Display())
	}
	a.remember(Record{Database: "alpha", Level: Watch, Version: 51})
	if got := a.Display(); got.Level != Watch || got.Version != 51 {
		t.Fatalf("watch not visible: %v", got)
	}
}
