package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/store"
)

// exec-binding-V01: a queue reference that no longer authorizes the run
// (not approved, decided by someone else, expired) is refused as a stale
// approval, never as a backend signal. These refusals precede any read,
// so no database is needed.
func TestVerifyQueuedDecision_RefusalReasons(t *testing.T) {
	approver := 7
	other := 8
	live := store.QueuedAction{ID: 41, Status: "approved", DecidedBy: &approver,
		ExpiresAt: time.Now().Add(time.Hour)}
	cases := map[string]struct {
		mutate func(*store.QueuedAction)
		actor  *int
		want   string
	}{
		"failed": {mutate: func(a *store.QueuedAction) { a.Status = "failed" },
			actor: &approver, want: "queue item 41 is failed"},
		"other actor": {mutate: func(*store.QueuedAction) {}, actor: &other,
			want: "not approved by this operator"},
		"no actor": {mutate: func(*store.QueuedAction) {}, want: "not approved by this operator"},
		"undecided": {mutate: func(a *store.QueuedAction) { a.DecidedBy = nil },
			actor: &approver, want: "not approved by this operator"},
		"expired": {mutate: func(a *store.QueuedAction) {
			a.ExpiresAt = time.Now().Add(-time.Hour)
		}, actor: &approver, want: "expired at"},
	}
	exec := New(nil, advisoryConfig(), time.Time{}, nopLog)
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			a := live
			tc.mutate(&a)
			ctx := context.WithValue(context.Background(), approvedProposalKey{}, a)
			err := exec.verifyQueuedDecision(ctx, tc.actor)
			if !errors.Is(err, ErrApprovalNotCurrent) {
				t.Fatalf("err = %v, want ErrApprovalNotCurrent", err)
			}
			if errors.Is(err, ErrBackendApprovalRequired) ||
				strings.Contains(err.Error(), "backend signal") {
				t.Fatalf("err = %v, reported as a backend signal", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %q, want it to say %q", err, tc.want)
			}
		})
	}
}

// Without a queue reference in the context there is nothing to verify.
func TestVerifyQueuedDecision_NoReference(t *testing.T) {
	exec := New(nil, advisoryConfig(), time.Time{}, nopLog)
	if err := exec.verifyQueuedDecision(context.Background(), nil); err != nil {
		t.Fatalf("no reference = %v, want nil", err)
	}
}

// api-security-02: a run refused because an earlier attempt for the
// finding is unresolved never ran, so its queue item is not left uncertain;
// a run whose own result is unknown still is.
func TestRunUncertainty_EarlierAttemptIsNotThisRun(t *testing.T) {
	refused := earlierAttemptRefusal(fmt.Errorf("%w: inspect the unresolved attempt "+
		"for finding 9", ErrIndeterminate))
	if !errors.Is(refused, ErrEarlierAttemptUnresolved) || !errors.Is(refused, ErrIndeterminate) {
		t.Fatalf("refusal = %v, want both the earlier-attempt and indeterminate marks", refused)
	}
	if got := RunUncertainty(refused); got != "" {
		t.Fatalf("RunUncertainty(earlier attempt) = %q, want \"\"", got)
	}
	own := fmt.Errorf("%w: inspect attempt 4: connection reset", ErrIndeterminate)
	if got := RunUncertainty(own); got != "indeterminate" {
		t.Fatalf("RunUncertainty(own attempt) = %q, want indeterminate", got)
	}
	unrecorded := fmt.Errorf("%w: reconcile attempt 4", ErrExecutedButUnrecorded)
	if got := RunUncertainty(unrecorded); got != "executed_but_unrecorded" {
		t.Fatalf("RunUncertainty(unrecorded) = %q", got)
	}
	plain := errors.New("check interrupted execution: connection refused")
	if earlierAttemptRefusal(plain) != plain || RunUncertainty(plain) != "" {
		t.Fatal("a failed check was marked as an earlier attempt or uncertain")
	}
}
