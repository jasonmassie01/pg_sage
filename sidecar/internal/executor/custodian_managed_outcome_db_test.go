package executor

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/policy"
)

// exec-binding-03: the custodian opens an execution attempt before it asks
// a managed provider to change max_slot_wal_keep_size. Only a provider
// write with an unknown result may leave that attempt indeterminate; a
// refusal before any write is a failed action, and a write that is not yet
// in effect is an executed change. Each is recorded and settles the attempt.

// managedProviderStub is a provider with a readable prior state.
type managedProviderStub struct {
	result  ManagedConfigResult
	err     error
	applies int
}

func (s *managedProviderStub) ReadParameter(context.Context, ManagedConfigChange) (
	ManagedParameterPrior, error) {
	return ManagedParameterPrior{Value: "-1", Default: "-1", Unit: "MB",
		Source: "system-default", Dynamic: true}, nil
}

func (s *managedProviderStub) ApplyParameter(context.Context, ManagedConfigChange) (
	ManagedConfigResult, error) {
	s.applies++
	return s.result, s.err
}

type managedRunResult struct {
	err      error
	sql      string
	attempt  string
	actionID *int64
	outcome  string
}

// runManagedWALBound submits one WAL bound of size through Apply against
// the stub provider and reads back its attempt and action.
func runManagedWALBound(t *testing.T, adapter *managedProviderStub,
	size string) managedRunResult {
	t.Helper()
	pool, ctx := requireDB(t)
	cfg := config.DefaultConfig()
	cfg.CloudEnvironment = "azure"
	decisionID := recordCustodianDecision(t, ctx, pool, "wal", "slot_bound")
	exec := New(pool, cfg, zeroTime(), func(string, string, ...any) {})
	exec.WithManagedConfigAdapter(adapter)
	exec.WithPolicyGate(&custodianGateCapture{verdict: policy.Decision{
		Verdict: policy.VerdictExecute, RiskTier: policy.RiskSafe, DecisionID: decisionID,
	}})
	r := managedRunResult{sql: "ALTER SYSTEM SET max_slot_wal_keep_size = '" + size + "'"}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM sage.execution_attempt
			WHERE effect_kind = 'custodian' AND operation = $1`, r.sql)
	})
	r.err = exec.SubmitCustodianProposal(ctx, CustodianProposal{Feature: "wal", SQL: r.sql,
		TargetObjects: []string{"slot:bench_none"}})
	if adapter.applies != 1 {
		t.Fatalf("provider asked %d times, want once (err %v)", adapter.applies, r.err)
	}
	if err := pool.QueryRow(ctx, `SELECT state, action_id FROM sage.execution_attempt
		WHERE effect_kind = 'custodian' AND operation = $1
		ORDER BY id DESC LIMIT 1`, r.sql).Scan(&r.attempt, &r.actionID); err != nil {
		t.Fatalf("read attempt (submit err %v): %v", r.err, err)
	}
	if r.actionID != nil {
		if err := pool.QueryRow(ctx, `SELECT outcome FROM sage.action_log WHERE id = $1`,
			*r.actionID).Scan(&r.outcome); err != nil {
			t.Fatalf("read action: %v", err)
		}
	}
	return r
}

func TestCustodianManagedPreWriteFailureSettlesAttempt(t *testing.T) {
	// A transient read before the PUT: the provider was never asked to
	// change anything, even though the cause is a timeout.
	cause := fmt.Errorf("azure: read parameter max_slot_wal_keep_size: %w: %w",
		ErrManagedNotSubmitted, context.DeadlineExceeded)
	r := runManagedWALBound(t, &managedProviderStub{err: cause}, "10304MB")
	if r.err == nil || errors.Is(r.err, ErrIndeterminate) {
		t.Fatalf("submit err = %v, want a failed (not indeterminate) action", r.err)
	}
	if r.attempt != "failed" || r.actionID == nil || r.outcome != "failed" {
		t.Fatalf("attempt=%s action=%v outcome=%q, want failed and recorded",
			r.attempt, r.actionID, r.outcome)
	}
}

func TestCustodianManagedNotEffectiveIsRecorded(t *testing.T) {
	stub := &managedProviderStub{result: ManagedConfigResult{
		Note: "azure parameter max_slot_wal_keep_size set to 10336; takes effect after a " +
			"server restart"}}
	r := runManagedWALBound(t, stub, "10336MB")
	if errors.Is(r.err, ErrIndeterminate) {
		t.Fatalf("submit err = %v: an applied change was left indeterminate", r.err)
	}
	if r.attempt != "recorded" || r.actionID == nil {
		t.Fatalf("attempt=%s action=%v, want the applied change recorded", r.attempt,
			r.actionID)
	}
	if r.outcome != "applied_pending_restart" {
		t.Fatalf("outcome = %q, want applied_pending_restart (not yet in effect)", r.outcome)
	}
}

// A write whose result is unknown still leaves the attempt for an operator.
func TestCustodianManagedUnknownWriteStaysIndeterminate(t *testing.T) {
	cause := fmt.Errorf("azure: set parameter max_slot_wal_keep_size: %w",
		context.DeadlineExceeded)
	r := runManagedWALBound(t, &managedProviderStub{err: cause}, "10368MB")
	if !errors.Is(r.err, ErrIndeterminate) || r.attempt != "indeterminate" ||
		r.actionID != nil {
		t.Fatalf("err=%v attempt=%s action=%v, want an open indeterminate attempt",
			r.err, r.attempt, r.actionID)
	}
}
