package handoff

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// Pure priority logic. Clock boundaries, simultaneous readers and SQL are
// covered by the coordinator's lock tests and the maintenance probes.
func pressure(t *testing.T, state string) *coordinator.View {
	t.Helper()
	v := measured()
	v.Discovery.Ratio = 1
	*v.Discovery.RecentExecMS = 100
	current := map[string]any{
		"state": state, "detail": "PRIVATE", "automatic": true, "dead_rows": 80,
		"threshold": 34, "active": state == "blocked", "waiting_for_lock": state == "blocked",
		"history_at": v.Discovery.From, "observed_at": v.Discovery.To,
	}
	out, err := json.Marshal(map[string]any{
		"current": current, "topic": "vacuum_debt", "state": "rising",
		"source": "autovacuum.json", "evidence": "table/av/public.jobs", "next": "PRIVATE",
	})
	if err != nil {
		t.Fatal(err)
	}
	v.Stages = []coordinator.Stage{{Name: "vacuum_debt", State: "done", Output: out}}
	return v
}

func TestActionableMaintenanceOutranksQuietComparison(t *testing.T) {
	for _, state := range []string{"blocked", "current_pressure"} {
		v := pressure(t, state)
		b := Build("sale", v, at)
		if b.Owner != "operator" || b.Task != "inspect" || b.Change != "held" ||
			!strings.Contains(b.Detail, "public.jobs") || !strings.Contains(b.Heading, "vacuum") ||
			b.Target != "" || b.Comparison == nil || b.Comparison.Doubled ||
			strings.Contains(b.Heading+b.Detail, "PRIVATE") {
			t.Fatalf("lost actionable %s %+v", state, b)
		}
		plan := submitted()
		plan.Stages = v.Stages
		b = Build("sale", plan, at)
		if b.Task != "review" || b.PlanID == "" || b.Change != "pending" {
			t.Fatalf("obscured plan %+v", b)
		}
	}
}

func TestMaintenanceNeedsRecordedSupport(t *testing.T) {
	for _, state := range []string{"active", "unknown", "changed_epoch", "", "unrecognized"} {
		v := pressure(t, state)
		if got := Build("sale", v, at); got.Task != "none" || got.Owner != "none" {
			t.Fatalf("invented pressure from %q %+v", state, got)
		}
	}
	for _, bad := range []string{"", "{", `{"current":{"state":"blocked"}}`} {
		v := pressure(t, "blocked")
		v.Stages[0].Output = json.RawMessage(bad)
		if got := Build("sale", v, at); got.Owner != "none" {
			t.Fatalf("incomplete %q %+v", bad, got)
		}
	}
}

func TestGuidanceForFailureOrAdminPause(t *testing.T) {
	v := measured()
	v.Stages = []coordinator.Stage{{Name: "failure", State: "failed",
		Output: []byte(`{"error_class":"connection","phase":"discovery"}`)}}
	v.State = "failed"
	got := Build("sale", v, at)
	if !strings.Contains(got.Heading, "connect") || !strings.Contains(got.Heading, "discovery") {
		t.Fatalf("connection hidden %+v", got)
	}
	v.State = "waiting_operator"
	if got = Build("sale", v, at); got.Owner != "admin" || !strings.Contains(got.Detail, "paused") ||
		!strings.Contains(got.Detail, "administrator") {
		t.Fatalf("unclear handoff %+v", got)
	}
}
