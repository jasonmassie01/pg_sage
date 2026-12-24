package api

import (
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/report"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// Each response belongs to one request. Do not share mutable fixtures between callers.
// TestScheduledModelPassOnBothGradeReaders exercises the real scheduler and HTTP/MCP reads.
func modelGradeResponse(state string, stages ...coordinator.Stage) reviewGradeResponse {
	out := buildReviewGrade([]rubric.Run{{ID: 41, Kind: rubric.KindReview}}, nil)
	out.Investigation = &reviewRecord{View: &coordinator.View{
		RunID: 41, Revision: 3, State: state, Stages: stages,
	}}
	return out
}

func TestReviewModelPassRunIdentity(t *testing.T) {
	completed := coordinator.Stage{Name: "model", State: "done", Attempt: 2}
	for _, change := range []func(*reviewGradeResponse){
		func(r *reviewGradeResponse) { r.Investigation = nil },
		func(r *reviewGradeResponse) { r.Investigation.RunID-- },
		func(r *reviewGradeResponse) { r.Latest.Kind = rubric.KindGrade },
		func(r *reviewGradeResponse) { r.Report.RunID++ },
		func(r *reviewGradeResponse) { r.Latest = nil },
	} {
		r := modelGradeResponse("concluded", completed)
		change(&r)
		before := *r.Report
		r.projectModelPass()
		if before.ModelPass != r.Report.ModelPass || r.Report.RunID != before.RunID {
			t.Fatalf("changed independent report: %+v -> %+v", before, *r.Report)
		}
	}
	empty := reviewGradeResponse{}
	empty.projectModelPass()
	if empty.Report != nil || empty.Investigation != nil {
		t.Fatal("invented a report for an empty read")
	}
	failed := modelGradeResponse("failed")
	failed.Investigation = nil
	failed.InvestigationError = "Investigation status unavailable"
	failed.projectModelPass()
	if p := failed.Report.ModelPass; p.Status != "unknown" || p.Model != "" || p.Reason == "" {
		t.Fatalf("unavailable read reported as a decision: %+v", p)
	}
}

func TestReviewModelPassAttemptAttribution(t *testing.T) {
	trace := func(name, raw string, attempt int64) coordinator.Stage {
		return coordinator.Stage{Name: "model_request_" + name, Attempt: attempt,
			State: "done", Output: json.RawMessage(raw)}
	}
	a := trace("1", `{"status":"done","model":"alpha"}`, 2)
	b := trace("2", `{"status":"done","model":"beta"}`, 2)
	old := trace("2", `{"status":"done","model":"older"}`, 1)
	bad := trace("2", `{"not-valid-json"`, 2)
	failed := trace("2", `{"status":"failed","model":"alpha"}`, 2)
	repeated := trace("2", `{"status":"done","model":"alpha"}`, 2)
	for _, tc := range []struct {
		want   string
		traces []coordinator.Stage
	}{
		{"alpha", []coordinator.Stage{a, old}},
		{"alpha", []coordinator.Stage{a, repeated}},
		{"alpha", []coordinator.Stage{failed, a}},
		{"", []coordinator.Stage{a, b}},
		{"", []coordinator.Stage{a, bad}},
		{"", []coordinator.Stage{old}},
		{"", []coordinator.Stage{failed}},
		{"", nil},
	} {
		// A wake reuses the model result from attempt 2, even on a failed new read.
		model := coordinator.Stage{Name: "model", State: "done", Attempt: 2}
		r := modelGradeResponse("failed", append(tc.traces, model)...)
		r.projectModelPass()
		if p := r.Report.ModelPass; p.Status != report.PassDone || p.Model != tc.want {
			t.Fatalf("pass %+v, want completed with model %q for %+v", p, tc.want, tc.traces)
		}
	}
}

func TestReviewModelPassTransitions(t *testing.T) {
	reserved := coordinator.Stage{Name: "model_reservation", Attempt: 3, State: "done"}
	lost := coordinator.Stage{Name: "model_reservation", Attempt: 2, State: "done"}
	failed := coordinator.Stage{Name: "model", State: "failed", Attempt: 3, Reason: "timeout"}
	skipped := coordinator.Stage{Name: "model", State: "skipped", Attempt: 3, Reason: "disabled"}
	old := coordinator.Stage{Name: "model", State: "done", Attempt: 2}
	for _, tc := range []struct {
		state  string
		stages []coordinator.Stage
		want   report.PassStatus
		reason string
	}{
		{"queued", nil, report.PassPending, ""},
		{"investigating", nil, report.PassPending, ""},
		{"investigating", []coordinator.Stage{reserved}, report.PassRunning, ""},
		{"investigating", []coordinator.Stage{old, reserved}, report.PassRunning, ""},
		{"investigating", []coordinator.Stage{lost}, "unknown", ""},
		{"cancelled", []coordinator.Stage{reserved}, "unknown", ""},
		{"concluded", nil, "unknown", ""},
		{"concluded", []coordinator.Stage{reserved, failed}, report.PassFailed, "timeout"},
		{"concluded", []coordinator.Stage{skipped}, report.PassSkipped, "disabled"},
	} {
		r := modelGradeResponse(tc.state, tc.stages...)
		r.projectModelPass()
		p := r.Report.ModelPass
		if p.Status != tc.want || p.Model != "" || (tc.reason != "" && p.Reason != tc.reason) ||
			(p.Status == "unknown" && p.Reason == "") {
			t.Fatalf("projection for %+v: got %+v", tc, p)
		}
	}
}
