package analyzer

import "maps"

const pendingSubscriptionAdvice = "Wait for a complete reading. " +
	"Check when the subscriber was last reachable."

// SubscriptionReport projects a reading for later display or delivery. The
// subscription may already have been replaced by the time a reader sees it.
// Never replay a name-based command. Keep the measured failure and next check.
// Other categories pass through without a replacement recommendation.
func SubscriptionReport(category string, detail map[string]any) (map[string]any, string) {
	if category != "subscription_errors" && category != "subscription_lag" {
		return detail, ""
	}
	view := maps.Clone(detail)
	delete(view, "manual_sql")
	delete(view, DetailApprovalRequired)
	switch {
	case view["resolution"] == "identity_retired":
		return view, "The monitored identity changed. Check the current subscription separately."
	case view["evidence_pending"] == true:
		return view, pendingSubscriptionAdvice
	case category == "subscription_lag":
		return view, "Check the apply worker, the publisher connection and the last message time."
	default:
		return view, "Confirm the current subscription identity and state. Check the subscriber " +
			"log for apply or synchronization errors before requesting any change."
	}
}
