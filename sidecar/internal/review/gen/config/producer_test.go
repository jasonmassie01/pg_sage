package config

import (
	"testing"

	proof "github.com/pg-sage/sidecar/internal/testsupport/producerproof"
)

// Cases share no mutable inputs. Concurrent consumers exercise the same immutable renderers.

func TestProducerSharedMemoryNeedsApproval(t *testing.T) {
	f := newFixture()
	f.measures.TempBytesPerHour = 2 * gib
	cs, _ := generate(t, f)
	c := only(t, cs, KindWorkMem)
	proof.Check(t, c.ActionType, c.ForwardSQL, c.RollbackSQL)
	// Never execute ALTER SYSTEM on a shared test server.
	if c.RollbackSQL != "ALTER SYSTEM RESET work_mem" || c.Approval != "approval_required" {
		t.Fatal(c)
	}
}
