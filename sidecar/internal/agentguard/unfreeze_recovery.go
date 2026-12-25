package agentguard

import (
	"context"
	"errors"
	"fmt"
)

// A role commit and the final control commit are separate. A rejected or
// ambiguous commit must never look like a successful release. Retain receipts
// and repeat the original narrowing operation only when roles may have changed.
func (s *Switch) incompleteUnfreeze(ctx context.Context, req UnfreezeRequest,
	res UnfreezeResult, cause error) (UnfreezeResult, error) {
	res.Unresolved = res.Pending || res.Applied || len(res.Clusters) != 0
	res.Applied, res.Pending = false, false
	if !res.Unresolved {
		return UnfreezeResult{}, cause
	}
	if len(res.Clusters) == 0 {
		return res, cause
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx),
		s.cfg.VerifyTimeout+2*s.cfg.LockTimeout)
	defer cancel()
	reason := fmt.Sprintf("unresolved unfreeze request %d; restore containment", res.RequestID)
	var rep KillReport
	var err error
	if res.Quorum == 1 && !res.SingleOperator {
		rep, err = s.Freeze(cleanup, FreezeRequest{PrincipalID: req.PrincipalID, Actor: req.Actor,
			Reason: reason})
	} else {
		rep, err = s.Kill(cleanup, KillRequest{Scope: KillScopePrincipal, ID: req.PrincipalID,
			Actor: req.Actor, Reason: reason})
	}
	res.Recontained = err == nil && rep.Verified && len(rep.Databases) > 0 && rep.ControlError == ""
	if !res.Recontained && err == nil {
		err = errors.New("containment could not be verified; inspect the freeze report")
	}
	return res, fmt.Errorf("agentguard: unfreeze unresolved after a role change: %w",
		errors.Join(cause, err))
}

// Preserve the exact targets used to plan the role changes. A recovery must
// reach those servers even if a database has since been replaced by name.
func (s *Switch) releaseSnapshot(ctx context.Context) (*Switch, error) {
	targets, err := s.targets(ctx)
	if err != nil {
		return nil, fmt.Errorf("agentguard: listing databases to unfreeze on: %w", err)
	}
	targets = append([]KillTarget(nil), targets...)
	snapshot := *s
	snapshot.targets = func(context.Context) ([]KillTarget, error) { return targets, nil }
	return &snapshot, nil
}
