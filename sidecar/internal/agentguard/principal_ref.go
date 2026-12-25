package agentguard

import "github.com/pg-sage/sidecar/internal/policy"

// PrincipalRef projects the verified identity into the standing policy gate.
func (id Identity) PrincipalRef(tool string) policy.PrincipalRef {
	ref := policy.PrincipalRef{ID: id.Principal.ID, Tool: tool, TaskID: id.TaskID,
		OnBehalfOf: id.OnBehalfOf}
	if id.Principal.SponsorUserID != nil {
		ref.SponsorID = *id.Principal.SponsorUserID
	}
	return ref
}
