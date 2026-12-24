package handoff

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// Pausing and resuming a scheduled investigation races real workers in
// coordinator. The handoff only describes its saved state.
func TestLockRetryOwnershipRequiresADueTimeAndReceipt(t *testing.T) {
	v := submitted()
	v.Plan = nil
	p := v.Discovery.Pilot
	p.Status, p.Proposal = "observe", nil
	p.Decision = "Wait for conflicting table locks to clear, then recheck the target."
	p.Conflict = &evidence.LockedIndex{
		Target: "public.jobs", Name: "job_ix", TableOID: 42, FindingID: "1384",
		Keys: []evidence.KeyAttribute{{Name: "tenant", Number: 1, TypeOID: 23}},
		Held: 2, Queued: 1,
	}
	when := at.Add(5 * time.Minute)
	v.State, v.NextWake = "queued", &when
	scheduledLockReceipt(t, v)
	b := Build("sale", v, at)
	if b.Target != "public.jobs" || len(b.Columns) != 1 || b.Columns[0] != "tenant" ||
		!strings.Contains(b.Detail, "2 held") || !strings.Contains(b.Detail, "1 queued") {
		t.Fatalf("missing contention summary %+v", b)
	}
	if b.Owner != "pg_sage" || b.Task != "observe" || b.CheckAt == nil ||
		!b.CheckAt.Equal(when) || !strings.Contains(b.Heading, "lock") ||
		b.Change != "held" || b.Comparison.Check != "" || b.PlanID != "" {
		t.Fatalf("scheduled recheck %+v", b)
	}
	v.NextWake = nil
	if b = Build("sale", v, at); b.Owner == "pg_sage" || b.CheckAt != nil {
		t.Fatalf("no schedule %+v", b)
	}
	v.NextWake = &when
	if b = Build("sale", v, when.Add(16*time.Minute)); b.Owner != "operator" || b.Task != "inspect" {
		t.Fatalf("overdue %+v", b)
	}
	v.State = "concluded"
	if b = Build("sale", v, at); b.Task != "inspect" || b.Owner != "operator" || b.CheckAt != nil {
		t.Fatalf("no second retry %+v", b)
	}
	if b.Target != "public.jobs" || !strings.Contains(b.Detail, "2 held") {
		t.Fatalf("refusal lost evidence %+v", b)
	}
	p.Database = "other"
	if b = Build("sale", v, at); b.Target != "" || strings.Contains(b.Detail, "2 held") {
		t.Fatalf("exposed another target %+v", b)
	}
	v.State = "waiting_operator"
	if b = Build("sale", v, at); b.Owner != "admin" || b.CheckAt != nil {
		t.Fatalf("operator overrides scheduled work %+v", b)
	}
}

// This read-only projection never schedules work. The coordinator owns the retry.
// Concurrent transitions, provider failures and database writes are exercised there.
func TestConcludedLockWaitNeedsAHumanAndAnExplicitReleaseCondition(t *testing.T) {
	v := submitted()
	v.Plan = nil
	p := v.Discovery.Pilot
	p.Status, p.Proposal = "observe", nil
	p.Decision = "Wait for conflicting table locks to clear, then recheck the target."
	wake := at.Add(time.Minute)
	v.NextWake = &wake // A stale timestamp alone cannot delegate another check.
	for _, stages := range [][]coordinator.Stage{
		nil,
		{{Name: "lock_recheck", State: "done"}},
		{{Name: "lock_recheck", State: "failed"}},
	} {
		v.Stages = stages
		b := Build("sale", v, at)
		if b.Task != "inspect" || b.Owner != "operator" || b.Change != "held" ||
			b.CheckAt != nil || b.PlanID != "" || b.Target != "" {
			t.Fatalf("concluded wait delegated or invented a target: %+v", b)
		}
		if !strings.Contains(b.Heading, "locks to clear") ||
			!strings.Contains(b.Detail, "blockers and transaction ages") ||
			!strings.Contains(b.Detail, "recheck the target") ||
			!strings.Contains(b.Detail, "No automatic retry is confirmed") {
			t.Fatalf("unclear wait and manual recheck conditions: %+v", b)
		}
	}
	p.Revision = ""
	if got := Build("sale", v, at); strings.Contains(got.Heading, "locks to clear") {
		t.Fatalf("unbound decision gave lock instructions: %+v", got)
	}
}
