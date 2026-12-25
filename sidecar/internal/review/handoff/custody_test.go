package handoff

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// Pure projection of persisted stages. Fences, concurrent handover and the
// provider contract are covered in coordinator and experiment database tests.
func TestCheckCloneOnMissingOrUnconfirmedCleanup(t *testing.T) {
	for _, result := range []string{
		"", `{"status":"unavailable","error_class":"missing_result"}`,
		`{"clone_state":"check_receipt","reason":"private"}`,
		`{"cleaned":false,"receipt_id":9223372036854775807}`,
	} {
		v := measured()
		v.State = "cancelled"
		v.Stages = []coordinator.Stage{{Name: "experiment_requested", State: "done", Attempt: 2}}
		if result != "" {
			v.Stages = append(v.Stages, coordinator.Stage{Name: "experiment", State: "partial",
				Attempt: 2, Output: json.RawMessage(result)})
		}
		b := Build("sale", v, at)
		if b.Owner != "admin" || b.Task != "inspect" || b.Change != "held" ||
			!strings.Contains(b.Heading, "clone") || !strings.Contains(b.Detail, "receipt") ||
			strings.Contains(b.Detail, "private") {
			t.Errorf("unsafe handoff for %s %+v", result, b)
		}
		if strings.Contains(result, "922337") && !strings.Contains(b.Detail, "9223372036854775807") {
			t.Error("lost exact receipt number")
		}
	}
}

func TestCloneRequestKeepsSeparateWorkAndRejectsOlderReceipt(t *testing.T) {
	v := submitted()
	v.Stages = []coordinator.Stage{
		{Name: "experiment_requested", State: "done", Attempt: 2},
		{Name: "experiment", State: "done", Attempt: 1, Output: json.RawMessage(`{"cleaned":true}`)},
	}
	b := Build("sale", v, at)
	if b.PlanID == "" || b.Owner != "admin" || b.Task != "inspect" || b.Change != "pending" {
		t.Fatalf("older cleanup hid a newer request %+v", b)
	}
	v.Plan.StepState, v.Plan.Status, v.Plan.Verdict = "failed", "halted", "regressed"
	id := int64(25)
	v.Plan.ActionID = &id
	b = Build("sale", v, at)
	if b.Task != "recover" || b.Owner != "operator" || !strings.Contains(b.Detail, "clone") {
		t.Fatalf("clone displaced urgent recovery or was lost %+v", b)
	}
}

func TestNoPhantomCloneEscalation(t *testing.T) {
	v := measured()
	v.State = "cancelled"
	for _, result := range []string{
		`{"clone_state":"not_started"}`, `{"cleaned":true,"receipt_id":3}`,
		`{"status":"advisory","cleaned":false}`,
	} {
		v.Stages = []coordinator.Stage{{Name: "experiment", State: "partial",
			Attempt: 1, Output: json.RawMessage(result)}}
		if b := Build("sale", v, at); b.Owner != "none" {
			t.Errorf("invented clone duty %+v", b)
		}
	}
	v.State = "investigating"
	v.Stages = []coordinator.Stage{{Name: "experiment_requested", State: "done",
		Attempt: v.Revision, StartedAt: at}}
	if b := Build("sale", v, at); b.Owner != "pg_sage" {
		t.Errorf("interrupted the provider %+v", b)
	}
}
