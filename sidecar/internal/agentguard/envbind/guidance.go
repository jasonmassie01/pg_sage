package envbind

import "slices"

// Fixed language only. Live identity, peer details, actor names, receipt
// contents and underlying errors belong in neither a notice nor a denial.
const allowedTarget = "Choose a verified database within the limit"

type guidance struct {
	reason string
	cause  string
	action string
}

// In priority order. Losing a receipt can also change the saved tuple.
// Explain the missing receipt first, unless conflicting labels need review.
var bindingGuidance = []guidance{
	{ReasonSourceUnavailable, "Environment checks are unavailable",
		"Ask the operator to check the environment verification service"},
	{ReasonNoControl, "There is no control database for environment checks",
		"Ask the operator to check the governance control database configuration"},
	{ReasonUnbound, "The database registration could not be verified",
		"Ask the operator to verify the database registration"},
	{ReasonInvalidEnvironment, "pg_sage could not interpret the reported environment",
		"Ask the operator to check whether this target has a valid, verified label"},
	{ReasonIdentityUnreadable, "pg_sage could not verify the current environment",
		"Ask the operator to check the database and control store connections"},
	{ReasonTwoLabels, "Matching database identities have conflicting environment labels",
		"Ask the owner to compare the registered targets and their labels before retrying"},
	{ReasonReceiptMismatch, "The branch receipt names a different resource",
		"Ask the owner to compare the branch target with the active clone receipt"},
	{ReasonReceiptMissing, "No active clone receipt could be verified for this branch",
		"Ask the owner to check the branch's clone record and expiry before retrying"},
	{ReasonUnverifiable, "Only the connection target is known",
		"Ask the operator to verify the cluster identity or provider resource"},
	{ReasonBindingChanged, "The observed database identity changed since the label was recorded",
		"Ask the owner to check the connection target against the original database"},
	{ReasonLabelUnverified, "The environment label is unverified",
		"Ask the owner to verify the database identity behind this label"},
	{ReasonApprovalPending, "An environment change is pending independent review",
		"Ask a different administrator to review the request and verify the target"},
	{ReasonApprovalExpired, "The environment change request expired",
		"Ask the owner to verify the target before requesting a fresh review"},
	{ReasonDefaultProd, "No environment label has been confirmed", allowedTarget},
	{ReasonLabelProd, "This database has a production label", allowedTarget},
}

func guidanceFor(reasons []string) guidance {
	for _, item := range bindingGuidance {
		if slices.Contains(reasons, item.reason) {
			return item
		}
	}
	return guidance{action: allowedTarget}
}

// Denial explains a limit without suggesting an approval that cannot bring
// the target into scope. It is called only after D3 has denied the request.
func (b Binding) Denial(limit Env) (cause, action string) {
	g := guidanceFor(b.Evidence.Reasons)
	if g.reason == ReasonApprovalPending || g.reason == ReasonApprovalExpired {
		if !b.Evidence.requested.Within(limit) {
			return "The requested environment also exceeds the limit", allowedTarget
		}
	}
	return g.cause, g.action
}

func refusal(reason string) error {
	g := guidanceFor([]string{reason})
	return &RefusedError{Reason: reason, Detail: g.cause, Fix: g.action}
}
