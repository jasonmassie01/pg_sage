package clone_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/clone"
)

// Each observer owns its timer and has no shared state. The live contracts
// supply integration coverage against the Admin API and Azure Resource Manager.
func TestAlloyDBDeletionObserver(t *testing.T) {
	for _, tc := range []struct {
		name    string
		visible int
		fault   error
	}{
		{"absent", 0, nil},
		{"asynchronous", 2, nil},
		{"lost ownership", 1, clone.ErrCloneLeftBehind},
		{"forbidden", 0, clone.ErrAlloyDBPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			find := func(ctx context.Context, id string) (string, bool, error) {
				calls++
				if id != adbName || ctx.Err() != nil || calls > tc.visible+1 {
					t.Fatalf("unexpected lookup %q at call %d: %v", id, calls, ctx.Err())
				}
				if calls <= tc.visible {
					return id, true, nil
				}
				return "", false, tc.fault
			}
			found, err := restoreAfterDelete(t.Context(), adbName, time.Millisecond, find)
			if found || !errors.Is(err, tc.fault) || calls != tc.visible+1 {
				t.Fatalf("found=%t err=%v calls=%d", found, err, calls)
			}
		})
	}
}

func TestAlloyDBDeletionObserverInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	find := func(context.Context, string) (string, bool, error) {
		calls++
		cancel()
		return adbName, true, nil
	}
	found, err := restoreAfterDelete(ctx, adbName, time.Second, find)
	if !found || !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("found=%t err=%v calls=%d", found, err, calls)
	}
}

func TestAzureRestoreDeletionObserver(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"dropping then absent", nil},
		{"permission lost", clone.ErrAzurePermission},
		{"ownership lost", clone.ErrCloneLeftBehind},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			earliest := time.Now().Add(15 * time.Minute)
			find := func(ctx context.Context, id string) (string, bool, error) {
				calls++
				deadline, ok := ctx.Deadline()
				if !ok || deadline.Before(earliest) || deadline.After(time.Now().Add(15*time.Minute)) {
					t.Fatalf("unexpected observer deadline %v", deadline)
				}
				if id != azName || calls > 2 {
					t.Fatalf("unexpected lookup %q at call %d", id, calls)
				}
				if calls == 1 {
					return id, true, nil
				}
				return "", false, tc.err
			}
			found, err := restoreAfterDelete(context.Background(), azName, time.Millisecond, find)
			if found || !errors.Is(err, tc.err) || calls != 2 {
				t.Fatalf("found=%t err=%v calls=%d", found, err, calls)
			}
		})
	}
}

func TestAzureRestoreDeletionObserverDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	find := func(context.Context, string) (string, bool, error) {
		t.Fatal("lookup after caller deadline")
		return "", false, nil
	}
	found, err := restoreAfterDelete(ctx, azName, time.Second, find)
	if !found || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected unconfirmed deletion after deadline, found=%t err=%v", found, err)
	}
}
