package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/plan"
	"github.com/pg-sage/sidecar/internal/review/report"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// Classifying errors is pure. Concurrent ownership and stale claims are exercised below.
func TestReviewFailureClasses(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
		retry bool
	}{
		{context.DeadlineExceeded, "timeout", true},
		{context.Canceled, "cancelled", false},
		{&pgconn.PgError{Code: "42501", Message: "private"}, "permission_denied", false},
		{&pgconn.PgError{Code: "42P01"}, "missing_dependency", false},
		{&pgconn.PgError{Code: "40001"}, "transaction_conflict", true},
		{&pgconn.PgError{Code: "08006"}, "connection", true},
		{&pgconn.PgError{Code: "57014"}, "query_cancelled", false},
		{&pgconn.PgError{Code: "55P03"}, "lock_unavailable", true},
		{&pgconn.PgError{Code: ""}, "database", false},
		{ErrFence, "ownership_lost", false}, {ErrBudget, "budget", false},
		{nil, "unknown", false}, {errors.New("private"), "unknown", false},
	} {
		got := failureOutput(fmt.Errorf("private cause: %w", tc.cause), nil)
		b, err := json.Marshal(got)
		if err != nil || got.ErrorClass != tc.want || got.Retryable != tc.retry ||
			strings.Contains(string(b), "private") || !strings.Contains(string(b), `"retryable":`) {
			t.Errorf("%T: %s, want %s/%v (%v)", tc.cause, b, tc.want, tc.retry, err)
		}
	}
}

func TestReviewStageSettlementAndRedaction(t *testing.T) {
	ctx := t.Context()
	c, id := fixture(t)
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil {
		t.Fatalf("claim %v, %v", ep, err)
	}
	ep.Phase = "evidence pack"
	if err := ep.stage(ctx, time.Now(), "experiment", "skipped",
		"clone experiments disabled", nil); err != nil {
		t.Fatal(err)
	}
	cause := &pgconn.PgError{Code: "42501", Message: "private SQL"}
	if err := ep.fail(ctx, cause); !errors.Is(err, cause) {
		t.Fatalf("lost stage failure: %v", err)
	}
	if err := ep.fail(ctx, context.DeadlineExceeded); !errors.Is(err, ErrFence) {
		t.Fatalf("terminal run accepted a second settlement: %v", err)
	}
	v, err := ByID(ctx, c.Pool, c.Database, id)
	if err != nil || v == nil || v.State != "failed" || v.Plan != nil {
		t.Fatalf("terminal state: %+v, %v", v, err)
	}
	b, err := json.Marshal(v)
	if err != nil || strings.Contains(string(b), "private") {
		t.Fatal("leaked driver text", err)
	}
	assertStageFields(t, v, "failure", map[string]any{
		"error_class": "permission_denied", "retryable": false, "phase": "evidence pack",
	})
	assertStageFields(t, v, "experiment", map[string]any{"skip_code": "disabled"})
}

func assertStageFields(t *testing.T, v *View, name string, want map[string]any) {
	t.Helper()
	for _, s := range v.Stages {
		if s.Name != name {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(s.Output, &doc); err != nil {
			t.Fatal(s.Name, err)
		}
		for k, val := range want {
			if doc[k] != val {
				t.Errorf("%s.%s = %v, want %v", name, k, doc[k], val)
			}
		}
		return
	}
	t.Fatalf("missing stage %s", name)
}

func TestReviewModelFailurePreservesReport(t *testing.T) {
	ctx := t.Context()
	c, id := fixture(t)
	c.Config.Review.ModelRuns = 1
	c.Platform, c.Version = "postgres", "17"
	c.Model = modelpass.Deps{Model: &previewModel{fail: true}, ModelName: "controlled",
		Store: modelpass.NewStore(c.Pool)}
	grade := rubric.Compute(rubric.V1(), nil)
	if err := c.Run(ctx, rubric.Outcome{RunID: id, Grade: grade}); err != nil {
		t.Fatal(err)
	}
	v, err := ByID(ctx, c.Pool, c.Database, id)
	if err != nil || v == nil || !strings.Contains(string(v.Report), "decision") || v.Plan != nil {
		t.Fatalf("deterministic report missing: %+v, %v", v, err)
	}
	var saved struct {
		Decision plan.Result   `json:"decision"`
		Analysis report.Report `json:"analysis"`
	}
	if err := json.Unmarshal(v.Report, &saved); err != nil ||
		saved.Decision.RunID != id || saved.Decision.Database != c.Database ||
		saved.Decision.Plan != nil || len(saved.Decision.Steps) != 0 ||
		saved.Analysis.ModelPass != report.PassFailed || saved.Analysis.Database != c.Database ||
		saved.Analysis.RubricVersion != grade.RubricVersion ||
		saved.Analysis.Consensus != report.ConsensusDeterministic || len(saved.Analysis.Sections) != 8 {
		t.Fatalf("run %d has no scoped deterministic decision after timeout: %v", id, err)
	}
	assertStageFields(t, v, "model", map[string]any{
		"error_class": "timeout", "retryable": true, "details": float64(0),
	})
}

func TestReviewSkipAndModelPolicy(t *testing.T) {
	for _, code := range []string{"timeout", "rate", "transport", "server", "auth", "malformed",
		"caller", "canceled", "", "caller data"} {
		f := modelFailure(code, 2)
		retry := code == "timeout" || code == "rate" || code == "transport" || code == "server"
		if f.Retryable != retry || f.ErrorClass == "" || f.ErrorClass == "caller data" || f.Details != 2 {
			t.Errorf("model class %q: %+v", code, f)
		}
	}
	cases := map[string]string{
		"token budget":            "budget",
		"discovery disabled":      "disabled",
		"no candidates to review": "not_applicable",
		"partial rubric evidence, rerun after producers recover": "missing_evidence",
		"review.model_pass is off":                               "disabled",
		"":                                                       "unavailable",
	}
	for reason, code := range cases {
		doc, err := json.Marshal(stageOutput("skipped", reason, 1))
		if err != nil || !strings.Contains(string(doc), `"skip_code":"`+code+`"`) {
			t.Fatalf("skip %q: %s %v", reason, doc, err)
		}
	}
	if got := stageOutput("done", "", 7); got != 7 {
		t.Fatalf("changed reference: %v", got)
	}
}
