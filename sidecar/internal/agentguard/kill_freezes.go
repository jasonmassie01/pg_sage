package agentguard

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Open freezes (agentgov-07): what GET /api/v1/agents/freezes shows, so
// the Agents page can show a kill's fleet or database flag and lift it.
// A read of the control database only, bounded to MaxListedFreezes rows.

// MaxListedFreezes bounds one freezes listing.
const MaxListedFreezes = 200

// ListedFreeze is one open sage.guard_freezes row. AfterKill marks a
// kill's freeze, whose lifting needs two admins.
type ListedFreeze struct {
	ReviewKey      string `json:"review_key,omitempty"`
	version        reviewSnapshot
	ID             int64           `json:"id"`
	Scope          string          `json:"scope"`
	Target         string          `json:"target"`
	Reason         string          `json:"reason"`
	SetBy          string          `json:"set_by"`
	SetAt          time.Time       `json:"set_at"`
	AfterKill      bool            `json:"after_kill"`
	PendingRelease *PendingRelease `json:"pending_release"`
}

// PendingRelease is the first admin's live request to lift a freeze; an
// expired request is no request, as the second admin's call treats it.
type PendingRelease struct {
	RequestID   int64     `json:"request_id"`
	RequestedBy string    `json:"requested_by"`
	RequestedAt time.Time `json:"requested_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// FreezeList is the open freezes, fleet first; Truncated says more were
// open than MaxListedFreezes.
type FreezeList struct {
	Items     []ListedFreeze `json:"freezes"`
	Truncated bool           `json:"truncated"`
}

type freezeQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// OpenFreezes lists the open freezes with keys for decisions that can be
// reviewed on this publication. It only needs a snapshot of local registration
// identities and a single bounded control read.
func (s *Switch) OpenFreezes(ctx context.Context) (FreezeList, error) {
	return s.openFreezes(ctx, "", "")
}

// OpenFreeze reads one named decision, including one outside the list limit.
func (s *Switch) OpenFreeze(ctx context.Context, scope, target string) (FreezeList, error) {
	valid := scope == "principal" && ValidID(target) || scope == "fleet" && target == "" ||
		scope == "database" && checkText("target", target, 1, 200) == nil
	if !valid {
		return FreezeList{}, invalid("invalid release target")
	}
	return s.openFreezes(ctx, scope, target)
}

func (s *Switch) openFreezes(ctx context.Context, scope, target string) (FreezeList, error) {
	out := FreezeList{Items: []ListedFreeze{}}
	err := s.withRoster(ctx, func(members []ReleaseRegistration) error {
		var err error
		out, err = queryFreezes(ctx, s.store.Pool(), scope, target)
		if err != nil {
			return err
		}
		for i := range out.Items {
			f := &out.Items[i]
			key, err := releaseIdentity(f.Scope, f.Target, members)
			if err == nil {
				single := s.cfg.SingleOperatorMode && (f.AfterKill || f.Scope != "principal")
				f.bindReview(key, single)
			}
			// Preserve the freeze in the response when a member cannot be
			// verified. A missing key disables any widening action.
			f.version = reviewSnapshot{}
		}
		return nil
	})
	return out, err
}

func queryFreezes(ctx context.Context, q freezeQuerier, scope, target string) (FreezeList, error) {
	rows, err := q.Query(ctx, freezeReviewSQL+`
 AND ($2::text='' OR (f.scope=$2 AND f.target=$3))
 ORDER BY CASE f.scope WHEN 'fleet' THEN 0 WHEN 'database' THEN 1 ELSE 2 END,
 f.set_at,f.id LIMIT $1`, MaxListedFreezes+1, scope, target)
	if err != nil {
		return FreezeList{}, fmt.Errorf("agentguard: listing freezes: %w", err)
	}
	items, err := pgx.CollectRows(rows, scanListedFreeze)
	if err != nil {
		return FreezeList{}, fmt.Errorf("agentguard: listing freezes: %w", err)
	}
	list := FreezeList{Items: items}
	if len(items) > MaxListedFreezes {
		list.Items, list.Truncated = items[:MaxListedFreezes], true
	}
	return list, nil
}
