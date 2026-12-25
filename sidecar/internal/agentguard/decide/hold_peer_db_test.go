package decide

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/agentguard"
)

// A stop written over the second connection must be visible while FOR SHARE is held.
func TestPeerStopDuringPrincipalHold(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := livePool(t)
	id := livePrincipal(t, pool, agentguard.StatusActive)
	stopped := make(chan struct{}, 1)
	stop := func() {
		select {
		case stopped <- struct{}{}:
		default:
		}
	}
	release, err := HoldWatched(ctx, pool, id, "primary", stop)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var kill int64
	err = pool.QueryRow(ctx, `INSERT INTO sage.guard_kills(scope,target,reason,requested_by)
		VALUES('principal',$1,'operator request','test') RETURNING id`, id).Scan(&kill)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, "DELETE FROM sage.guard_kills WHERE id=$1", kill); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("peer stop was not seen while the principal was held")
	}
	release()
	again, err := HoldWatched(ctx, pool, id, "primary", stop)
	var denied *agentguard.DeniedError
	if again != nil || !errors.As(err, &denied) || denied.Reason != agentguard.ReasonFrozen {
		t.Fatalf("second hold acquired during a pending stop: %v", err)
	}
}
