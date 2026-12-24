package inbox

import (
	"context"
	"errors"
	"strconv"
	"time"
)

// ObserveNotice holds only an administration task, a display name and a durable
// identity. Keep connection details, owners and raw diagnostics out of the Inbox.
type ObserveNotice struct {
	RegistrationID string
	Database       string
	State          string
	Task           string
	Reason         string
	Urgency        string
	At             time.Time
	DueAt          *time.Time
}

// ObserveAttention is attached only to an administrator's unfiltered view. The
// callback reads the control database once. Its bool signals omitted records.
func ObserveAttention(read func(context.Context) ([]ObserveNotice, bool, error)) Source {
	return FleetWide(func(ctx context.Context, name string) ([]Item, error) {
		if name != "" || read == nil {
			return nil, ErrUnavailable
		}
		rows, partial, err := read(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, errors.New("could not read observe-only visits")
		}
		res := Result{CountsByKind: make(map[Kind]int)}
		for _, r := range rows {
			i, ok := observeItem(r)
			if !ok {
				partial = true
				continue
			}
			res.Items = append(res.Items, i)
		}
		// Apply the same priority as the final listing before capping the source.
		finish(&res, attentionCap)
		if partial || res.Truncated {
			return res.Items, errSourceLimited
		}
		return res.Items, nil
	})
}

func observeItem(n ObserveNotice) (Item, bool) {
	id, err := strconv.ParseInt(n.RegistrationID, 10, 64)
	if err != nil || attentionID(id) != n.RegistrationID || n.Database == "" {
		return Item{}, false
	}
	title := ""
	switch n.Task {
	case "review_exposure":
		title = "Review exposed access"
	case "review_ttl":
		title = "Review database expiry"
	case "restore_access":
		title = "Restore access for the read-only visit"
	case "inspect_sweep":
		title = "Check the missed or failed visit"
	case "verify_identity":
		title = "Verify the database registration"
	case "check_coverage":
		title = "Check incomplete exposure results"
	default:
		return Item{}, false
	}
	risk := RiskModerate
	if n.Urgency == "high" {
		risk = RiskHigh
	}
	return Item{
		Kind: KindAdvice, ID: "observe-" + n.RegistrationID, Database: n.Database,
		Title: title, Why: n.Reason, Risk: risk, CreatedAt: n.At, DueAt: n.DueAt,
		Source: "sage.observe_sweeps",
		Href:   "#/manage-databases?tab=discovered&registration_id=" + n.RegistrationID,
		Attention: &Attention{Category: "observe_only", Owner: "admin", Task: n.Task,
			State: n.State, Change: "Inspect the registration and its latest read-only visit.",
			RegistrationID: n.RegistrationID},
	}, true
}
