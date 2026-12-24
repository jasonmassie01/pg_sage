//go:build wired

package wired

import (
	"context"
	"testing"
	"time"
)

// Keep the build in progress with a real writer. No private hooks or startup flags.
func (s *shop) holdBuild() (approval, func()) {
	c := s.ask()
	ctx := s.t.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	done := false
	release := func() {
		if !done {
			done = true
			if err := tx.Rollback(context.Background()); err != nil {
				s.t.Error(err)
			}
		}
	}
	s.t.Cleanup(release)
	if _, err = tx.Exec(ctx, "UPDATE order_items SET order_id=2 WHERE id=1"); err != nil {
		s.t.Fatal(err)
	}
	if code := s.approve(c); code != 202 {
		s.t.Fatalf("waiting build: %d", code)
	}
	s.until("actual build blocked on a writer", time.Minute, s.building)
	return c, release
}

func (s *shop) building() bool {
	var active bool
	err := s.pool.QueryRow(s.t.Context(), `SELECT EXISTS(
 SELECT FROM pg_stat_progress_create_index WHERE relid='order_items'::regclass
 AND datid=(SELECT oid FROM pg_database WHERE datname=current_database()))`).Scan(&active)
	if err != nil {
		s.t.Fatal(err)
	}
	return active
}

func TestWired_UI08_StopInterruptsBuild(t *testing.T) {
	s := openShop(t)
	c, release := s.holdBuild()
	var result struct{ Status string }
	code := s.call("POST", "/api/v1/emergency-stop?database="+s.name, nil, &result)
	if code != 200 || result.Status != "stopped" {
		t.Fatalf("stop: %d %q", code, result.Status)
	}
	s.until("the build to stop", 15*time.Second, func() bool { return !s.building() })
	release()
	if code := s.approve(c); code/100 != 4 || s.indexes(true) != 0 {
		t.Fatalf("reused an approval after stop: %d", code)
	}
}

func TestWired_CHG10_RestartReconcilesAnInterruptedBuild(t *testing.T) {
	s := openShop(t)
	c, release := s.holdBuild()
	s.halt()
	release()
	s.start()
	s.until("durable result after process loss", 2*time.Minute, func() bool {
		var settled bool
		err := s.pool.QueryRow(t.Context(), `SELECT NOT holds_change_slot AND status NOT IN
 ('approved','pending') FROM sage.action_queue WHERE id=$1`, c.ID).Scan(&settled)
		if err != nil {
			t.Fatal(err)
		}
		return settled && !s.building()
	})
	if n := s.indexes(false); n > 1 {
		t.Fatalf("replayed interrupted build: %d indexes", n)
	}
	if code := s.approve(c); code/100 != 4 {
		t.Fatalf("old approval reused: %d", code)
	}
}
