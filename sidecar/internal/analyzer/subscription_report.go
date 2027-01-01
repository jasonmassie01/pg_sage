package analyzer

import (
	"context"
	"maps"
	"strings"
)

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
	case view["legacy_suppression_review"] == true:
		return view, legacySuppressionAdvice
	case category == "subscription_lag":
		return view, "Check the apply worker, the publisher connection and the last message time."
	default:
		return view, "Confirm the current subscription identity and state. Check the subscriber " +
			"log for apply or synchronization errors before requesting any change."
	}
}

// A legacy mute is evidence of an operator decision, not proof of
// identity. Keep the OID finding visible for review. Delivery checks
// both the live mute and this flag before releasing a held notification.
const legacySuppressionAdvice = "Check the current subscription OID and review " +
	"the old name-based suppression before changing either alert."

func (a *Analyzer) markLegacySuppressions(ctx context.Context, findings []Finding) {
	if a.pool == nil {
		return
	}
	var candidates []Finding
	lookup := map[int]identity{}
	for i, f := range findings {
		if !subscriptionCategory(f.Category) || !strings.HasPrefix(f.ObjectIdentifier,
			"subscription-oid:") {
			continue
		}
		name, ok := f.Detail["subscription"].(string)
		if !ok || name == "" {
			continue
		}
		key := identity{f.Category, "subscription:" + name}
		lookup[i] = key
		candidates = append(candidates, Finding{Category: key.category, ObjectIdentifier: key.object})
	}
	if len(candidates) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, a.subscriptionLimit())
	defer cancel()
	muted, err := activeSuppressions(ctx, a.catalog(), candidates)
	if err != nil {
		a.logFn("WARN", "check name-based subscription suppressions: %v", err)
	}
	for i, key := range lookup {
		if err == nil && !muted[key] {
			continue
		}
		f := &findings[i]
		f.Detail = maps.Clone(f.Detail)
		f.Detail["legacy_suppression_review"] = true
		f.Title += " (review suppression)"
		f.Recommendation += " " + legacySuppressionAdvice
	}
}
