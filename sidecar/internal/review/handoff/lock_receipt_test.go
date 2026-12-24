package handoff

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/bridge/evidence"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

func scheduledLockReceipt(t *testing.T, v *coordinator.View) {
	t.Helper()
	v.RemainingCalls = 2
	v.Pack = strings.Repeat("a", 64)
	v.Report = json.RawMessage(`{"state":"held"}`)
	v.Discovery.Contrast = &coordinator.Contrast{}
	ticket, err := json.Marshal(v.Discovery.Pilot.Conflict)
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(v.Discovery)
	if err != nil {
		t.Fatal(err)
	}
	v.Stages = []coordinator.Stage{
		{Name: "discovery", State: "done", Attempt: 2, Output: before},
		{Name: "lock_recheck", State: "done", Attempt: 2, Output: ticket},
	}
}

func queuedCheck(t *testing.T) *coordinator.View {
	t.Helper()
	v := submitted()
	v.Plan = nil
	wake := at.Add(5 * time.Minute)
	v.NextWake, v.State = &wake, "queued"
	p := v.Discovery.Pilot
	p.Status, p.Proposal = "observe", nil
	p.Decision = "Wait for conflicting table locks to clear, then recheck the target."
	p.Conflict = &evidence.LockedIndex{Target: "public.orders", FindingID: "102", TableOID: 42,
		Name: "orders_ix", Held: 1,
		Keys: []evidence.KeyAttribute{{Name: "tenant", Number: 1, TypeOID: 23}}}
	scheduledLockReceipt(t, v)
	return v
}

func TestLockRetryRequiresOneUnspentScheduleForThisSample(t *testing.T) {
	for name, alter := range map[string]func(*coordinator.View){
		"missing":       func(v *coordinator.View) { v.Stages[1].Output = nil },
		"wrong attempt": func(v *coordinator.View) { v.Stages[1].Attempt++ },
		"invalid":       func(v *coordinator.View) { v.Stages[0].Output = json.RawMessage("bad") },
		"legacy": func(v *coordinator.View) {
			v.Stages = []coordinator.Stage{{Name: "lock_recheck", State: "done"}}
		},
		"old target":     func(v *coordinator.View) { v.Discovery.Pilot.Conflict.TableOID++ },
		"changed counts": func(v *coordinator.View) { v.Discovery.Pilot.Conflict.Queued++ },
		"other database": func(v *coordinator.View) { v.Discovery.Pilot.Database = "billing" },
		"new sample":     func(v *coordinator.View) { v.Discovery.RecentPairs++ },
		"consumed": func(v *coordinator.View) {
			v.Stages = append(v.Stages, coordinator.Stage{Name: "lock_started", State: "done"})
		},
		"concluded": func(v *coordinator.View) {
			v.Stages = append(v.Stages, coordinator.Stage{Name: "lock_result", State: "partial"})
		},
		"duplicate":      func(v *coordinator.View) { v.Stages = append(v.Stages, v.Stages[1]) },
		"no budget":      func(v *coordinator.View) { v.RemainingCalls = 1 },
		"missing expiry": func(v *coordinator.View) { v.Deadline = time.Time{} },
	} {
		t.Run(name, func(t *testing.T) {
			v := queuedCheck(t)
			alter(v)
			b := Build("sale", v, at)
			if b.Owner != "operator" || b.Task != "inspect" || b.CheckAt != nil || b.PlanID != "" ||
				b.Target != "" || b.Change != "held" || !strings.Contains(b.Detail, "blockers") {
				t.Fatalf("uncertain request delegated or disclosed an unconfirmed target: %+v", b)
			}
		})
	}
}

func TestLockRetryNamesTheImmediateWorkInTheHeading(t *testing.T) {
	v := queuedCheck(t)
	v.State = "concluded"
	b := Build("sale", v, at)
	if !strings.HasPrefix(b.Heading, "Inspect blockers now") ||
		!strings.Contains(b.Heading, "locks to clear") || b.Owner != "operator" || b.Task != "inspect" {
		t.Fatalf("must make the immediate work and release condition visible: %+v", b)
	}
	v.State = "queued"
	when := at.Add(-15 * time.Minute)
	v.NextWake = &when
	b = Build("sale", v, at)
	if b.CheckAt == nil || !b.CheckAt.Equal(when) || b.Owner != "pg_sage" || b.Task != "observe" {
		t.Fatalf("valid schedule at the grace boundary lost: %+v", b)
	}
	when = when.Add(-time.Nanosecond)
	if b = Build("sale", v, at); b.CheckAt != nil || b.Owner != "operator" {
		t.Fatalf("overdue retry advertised: %+v", b)
	}
}

func TestLockRetryLimitsAssurancesAndDistinguishesAnOverdueRead(t *testing.T) {
	v := queuedCheck(t)
	b := Build("sale", v, at)
	if !strings.Contains(b.Detail, "cannot approve") ||
		!strings.Contains(b.Detail, "scheduled") || b.Owner != "pg_sage" ||
		!strings.Contains(b.Detail, "recheck") || b.CheckAt == nil {
		t.Fatalf("the read must not assert an approval policy: %+v", b)
	}
	b = Build("sale", v, v.NextWake.Add(16*time.Minute))
	if b.Owner != "operator" || b.CheckAt != nil || b.Target != "public.orders" ||
		!strings.Contains(b.Heading, "overdue") || !strings.Contains(b.Detail, "1 held") ||
		!strings.Contains(b.Detail, "16 min") {
		t.Fatalf("overdue must retain the historical target and age: %+v", b)
	}
	v.Stages = append(v.Stages, coordinator.Stage{Name: "lock_started", State: "done"})
	if b = Build("sale", v, at); b.CheckAt != nil || b.Target != "" ||
		!strings.Contains(b.Detail, "already started") || b.Owner != "operator" {
		t.Fatalf("a consumed check can never be promised again: %+v", b)
	}
}
