package agentguard

import "context"

// Exercise the same read-before-vote protocol as an operator. Explicit stale
// review tests call Switch.Release and Switch.Unfreeze directly, retaining
// the exact key they originally read. No production call synthesizes a key.
func (s *Switch) reviewedRelease(ctx context.Context, req ReleaseRequest) (UnfreezeResult, error) {
	scope := "database"
	if req.Scope == KillScopeAll {
		scope = "fleet"
	}
	key, err := s.readReviewKey(ctx, scope, req.Database)
	if err != nil {
		return UnfreezeResult{}, err
	}
	req.ReviewKey = key
	return s.Release(ctx, req)
}

func (s *Switch) reviewedUnfreeze(ctx context.Context,
	req UnfreezeRequest) (UnfreezeResult, error) {
	key, err := s.readReviewKey(ctx, "principal", req.PrincipalID)
	if err != nil {
		return UnfreezeResult{}, err
	}
	req.ReviewKey = key
	return s.Unfreeze(ctx, req)
}

func (s *Switch) readReviewKey(ctx context.Context, scope, target string) (string, error) {
	list, err := s.OpenFreeze(ctx, scope, target)
	if err != nil || len(list.Items) == 0 {
		return "", err
	}
	return list.Items[0].ReviewKey, nil
}
