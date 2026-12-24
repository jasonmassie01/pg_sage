package api

import (
	"encoding/json"
	"strings"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/report"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// The active investigation can be older than the grade. Keep that grade's
// templated report unless its own investigation carries the model receipts.
func (r *reviewGradeResponse) projectModelPass() {
	if r.Latest == nil || r.Latest.Kind != rubric.KindReview || r.Report == nil ||
		r.Report.RunID != r.Latest.ID {
		return
	}
	if r.InvestigationError != "" {
		r.Report.ModelPass = report.RunPass{Status: "unknown", Reason: "investigation unavailable"}
		return
	}
	i := r.Investigation
	if i != nil && i.View != nil && i.RunID == r.Latest.ID {
		r.Report.ModelPass = investigationModelPass(i.View)
	}
}

// A later observation wake can reuse the first model pass. A newer
// reservation or request alone cannot establish a successful result.
func investigationModelPass(v *coordinator.View) report.RunPass {
	var result coordinator.Stage
	var attempt int64
	for _, s := range v.Stages {
		switch {
		case s.Name == "model" && s.Attempt > result.Attempt:
			result = s
		case s.Name == "model_reservation", strings.HasPrefix(s.Name, "model_request_"):
			attempt = max(attempt, s.Attempt)
		}
	}
	if result.Attempt > 0 && result.Attempt >= attempt && result.Attempt <= v.Revision {
		pass := report.RunPass{Status: report.PassStatus(result.State), Reason: result.Reason}
		switch pass.Status {
		case report.PassDone:
			pass.Model = completedReviewModel(v.Stages, result.Attempt)
			return pass
		case report.PassFailed, report.PassSkipped:
			return pass
		}
	}
	if result.Attempt == 0 && attempt == 0 &&
		(v.State == "queued" || v.State == "investigating" || v.State == "waiting_operator") {
		return report.RunPass{Status: report.PassPending}
	}
	if attempt > result.Attempt && attempt == v.Revision && v.State == "investigating" {
		return report.RunPass{Status: report.PassRunning}
	}
	return report.RunPass{Status: "unknown", Reason: "no conclusive model receipt"}
}

// The model field identifies the actual provider's model on the recorded pass.
// Never substitute the configured route, a different attempt or a failed sample.
func completedReviewModel(stages []coordinator.Stage, attempt int64) string {
	var model string
	var done bool
	for _, s := range stages {
		if s.Attempt != attempt || !strings.HasPrefix(s.Name, "model_request_") {
			continue
		}
		var trace struct {
			Model  string `json:"model"`
			Status string `json:"status"`
		}
		if s.State != "done" || json.Unmarshal(s.Output, &trace) != nil ||
			strings.TrimSpace(trace.Model) == "" || (model != "" && trace.Model != model) {
			return ""
		}
		model = trace.Model
		done = done || trace.Status == "done"
	}
	if !done {
		return ""
	}
	return model
}
