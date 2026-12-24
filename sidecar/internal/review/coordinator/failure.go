package coordinator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// Retryable describes a read under a new, valid claim and budget. It never
// authorizes a new model reservation or a retry of a production effect.
type stageFailure struct {
	ErrorClass string `json:"error_class"`
	Retryable  bool   `json:"retryable"`
	Phase      string `json:"phase,omitempty"`
	Details    any    `json:"details,omitempty"`
}

func failureOutput(err error, details any) stageFailure {
	class, retry := classifyFailure(err)
	return stageFailure{ErrorClass: class, Retryable: retry, Details: details}
}

func classifyFailure(err error) (string, bool) {
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, ErrFence):
		return "ownership_lost", false
	case errors.Is(err, workpack.ErrNoPseudonymKey):
		return "identifier_key", false
	case errors.Is(err, ErrBudget):
		return "budget", false
	case errors.Is(err, context.DeadlineExceeded), pgconn.Timeout(err):
		return "timeout", true
	case errors.Is(err, context.Canceled):
		return "cancelled", false
	case errors.As(err, &pg):
		return sqlFailure(pg.Code)
	case pgconn.SafeToRetry(err):
		return "connection", true
	}
	return "unknown", false
}

func sqlFailure(code string) (string, bool) {
	switch code {
	case "42501", "28000", "28P01":
		return "permission_denied", false
	case "42P01", "42703", "42883", "3F000":
		return "missing_dependency", false
	case "40001", "40P01":
		return "transaction_conflict", true
	case "55P03":
		return "lock_unavailable", true
	case "57014":
		return "query_cancelled", false
	case "08000", "08001", "08003", "08006", "57P01", "57P02", "57P03", "53300":
		return "connection", true
	}
	return "database", false
}

// Whitelist provider classes. Never infer a retry from free-form provider text.
func modelFailure(code string, done int) stageFailure {
	switch code {
	case "timeout", "rate", "transport", "server":
		return stageFailure{ErrorClass: code, Retryable: true, Details: done}
	case "auth", "malformed", "caller", "canceled":
		return stageFailure{ErrorClass: code, Details: done}
	default:
		return stageFailure{ErrorClass: "model_review", Details: done}
	}
}

func (e *episode) modelStage(ctx context.Context, start time.Time, rep report.Report) error {
	var output any = rep.RunsDone
	why := rep.ModelPassReason
	if rep.ModelPass == report.PassFailed {
		output = modelFailure(rep.ModelErrorClass, rep.RunsDone)
		why = "model review failed, deterministic analysis retained"
	}
	return e.stage(ctx, start, "model", string(rep.ModelPass), why, output)
}

const (
	proposalsOff    = "review.deep_review.proposals_enabled is off"
	noIndexProposal = "no supported index proposal"
)

func stageOutput(state, why string, output any) any {
	if state != "skipped" {
		return output
	}
	code := "unavailable"
	switch why {
	case "token budget":
		code = "budget"
	case proposalsOff, "clone experiments disabled", "discovery disabled", "review.model_pass is off",
		"the model is disabled", "review.model_pass turned off mid-review":
		code = "disabled"
	case noIndexProposal, "no column statistics candidate", "no candidates to review":
		code = "not_applicable"
	case "partial rubric evidence, rerun after producers recover":
		code = "missing_evidence"
	}
	return map[string]any{"skip_code": code, "details": output}
}

// Capture a terminal receipt even on an episode timeout. Without an
// acknowledged receipt, leave the expired lease recoverable by the scheduler.
// A cancelled parent means the leader stopped (shutdown, fleet removal) or
// the claim was lost or unconfirmed: that is no verdict on the review.
func (e *episode) fail(parent context.Context, cause error) error {
	if errors.Is(cause, ErrFence) {
		return cause
	}
	if parent.Err() != nil {
		return errors.Join(cause, e.release(parent))
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	failure := failureOutput(cause, nil)
	failure.Phase = e.Phase
	why := e.Phase + " unavailable"
	if failure.ErrorClass == "identifier_key" {
		why = "identifier hashing unavailable, check encryption_key and control database access"
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		why = "episode time limit reached"
	}
	stop := stageStop{code: "upstream_failure", failure: &failure}
	return errors.Join(cause, e.settle(ctx, "failed", why, stop))
}

// release ends the lease of an interrupted episode without settling it, so
// the next leader resumes it at once with a new revision and fresh reads.
func (e *episode) release(parent context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer cancel()
	_, err := e.Pool.Exec(ctx, `/* pg_sage */ UPDATE sage.review_investigation
 SET lease_until=now(),updated_at=now() WHERE `+owns, e.RunID, e.Owner, e.Revision, e.Database)
	if err != nil {
		return fmt.Errorf("release interrupted review %d: %w", e.RunID, err)
	}
	return nil
}
