package policy

import "context"

// proposalDecision applies standing team rules and earned autonomy after
// facts, permission and requests with an explicit principal are resolved.
func (gate *authorizationGate) proposalDecision(ctx context.Context, runtime RuntimeState,
	req ActionRequest) Decision {
	if observeOnly(runtime) {
		return blockedAs(VerdictObserveOnly, ReasonObserveOnly)
	}
	if runtime.TrustLevel != TrustAdvisory && runtime.TrustLevel != TrustAutonomous {
		return blocked(ReasonUnknownTrustLevel, runtime.TrustLevel)
	}
	if decision, ask := gate.permissionQuestion(ctx, runtime, req); ask {
		return decision
	}
	doc, decision, stop, note := gate.documentDecision(ctx, req, runtime)
	if !stop {
		decision = withDocumentBounds(doc, gate.selfInitiatedDecision(doc, runtime, req))
	}
	decision = gate.restrictAutonomy(ctx, doc, runtime, req, decision)
	decision = note.stamp(gate.askInstead(runtime, req, decision))
	return gate.awaitVerification(ctx, req, decision)
}
