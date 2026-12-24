package executor

import (
	"context"

	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/policy"
)

// RequestReview wakes the existing HA-aware orchestrator. Coalesce edits so
// none of them can start a second, independent cycle.
func (e *Executor) RequestReview() {
	select {
	case e.reviewRequested <- struct{}{}:
	default:
	}
}

func (e *Executor) ReviewRequests() <-chan struct{} { return e.reviewRequested }

// WithPermission is installed before the first worker and remains immutable.
// A missing record on a running executor must never enable a fallback grant.
func (e *Executor) WithPermission(s *permission.Store) { e.permissions = s }

func (e *Executor) PermissionStore() *permission.Store { return e.permissions }

func (e *Executor) bindPermission(ctx context.Context, state *policy.RuntimeState) {
	if e.permissions == nil {
		return
	}
	row, err := e.permissions.Read(ctx)
	if err != nil {
		state.Permission = &permission.Record{}
		state.TrustLevel = policy.TrustObservation
		return
	}
	state.Permission = &row
	state.TrustLevel = permissionTrust(row, state.TrustLevel)
	if row.Level == permission.AskMe {
		state.ExecutionMode = policy.ExecutionApproval
	}
}

// Keep operator choices separate from the unattended class and window
// limits. An explicit Ask can authorize reviewed work on a new installation.
// An upgrade never silently raises the effective trust level.
func permissionTrust(row permission.Record, prior string) string {
	switch row.Level {
	case permission.AskMe, permission.ActFor:
		if row.Source == "upgrade" {
			return prior
		}
		if row.Level == permission.ActFor {
			return policy.TrustAutonomous
		}
		return policy.TrustAdvisory
	default:
		return policy.TrustObservation
	}
}

func (e *Executor) CurrentTrust(ctx context.Context) string {
	state := policy.RuntimeState{TrustLevel: e.TrustLevel()}
	e.bindPermission(ctx, &state)
	return state.TrustLevel
}

// DisplayTrust reports the permission already observed by this registration
// without connecting to each database during a fleet page refresh.
func (e *Executor) DisplayTrust(prior string) string {
	if e == nil || e.permissions == nil {
		return prior
	}
	return permissionTrust(e.permissions.Display(), prior)
}
