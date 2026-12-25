package retention

// agentGateExemptions: approvals of agent policy proposals are the
// two-person and single-operator audit record (spec §6.11, G1-14).
// Keep evidence of all approvals for the life of their policy version.
var agentGateExemptions = map[string]string{
	"policy_approvals": "approval audit of policy versions, deleted with its version " +
		"(ON DELETE CASCADE), including single-operator decisions",
}
