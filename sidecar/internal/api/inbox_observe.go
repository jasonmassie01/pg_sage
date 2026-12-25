package api

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/inbox"
)

// Admit an unfiltered fleet administrator only. A scoped manager never
// holds a reader. Recheck access when the service does its asynchronous read.
func observeAttentionSource(ctx context.Context, mgr *fleet.DatabaseManager) inbox.Source {
	if !observeAdmin(ctx) || mgr.ObserveReader() == nil {
		return nil
	}
	return inbox.ObserveAttention(func(ctx context.Context) ([]inbox.ObserveNotice, bool, error) {
		if !observeAdmin(ctx) {
			return nil, false, inbox.ErrUnavailable
		}
		res, err := fleet.ReadObserveCoverage(ctx, mgr.ObserveReader(), 0, time.Now().UTC())
		if err != nil {
			return nil, false, err
		}
		var out []inbox.ObserveNotice
		for _, m := range res.Members {
			if !m.Enabled || m.Tier != "observe_only" || m.Urgency == "none" {
				continue
			}
			var at time.Time
			if m.SweptAt != nil {
				at = *m.SweptAt
			} else if m.RegisteredAt != nil {
				at = *m.RegisteredAt
			}
			out = append(out, inbox.ObserveNotice{
				RegistrationID: m.RegistrationID, Database: m.Name, State: m.Status,
				Task: m.NextAction, Urgency: m.Urgency, Reason: m.Reason, At: at, DueAt: m.ExpiresAt,
			})
		}
		// A known failed visit is a complete task, even when the measurement
		// is incomplete. Signal truncation only when rows may have been lost.
		return out, res.Truncated, nil
	})
}
