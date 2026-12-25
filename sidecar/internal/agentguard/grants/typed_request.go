package grants

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/agentguard/asklimit"
)

// A repeat keeps the expiry, actor and reason the operator originally saw.
// Older capability calls retain their separate audit semantics.
func recordRequest(ctx context.Context, t Target, principal string, in CapabilityRequest,
	status string, ttl time.Duration) (Request, error) {
	if status != RequestPending || !asklimit.Bound(ctx) {
		return insertRequest(ctx, t.Pool, t.ID, principal, in, status, ttl)
	}
	objects, err := json.Marshal(in.Objects)
	if err != nil {
		return Request{}, err
	}
	var r Request
	err = asklimit.Reserve(ctx, t.Pool, func(tx pgx.Tx, n int) error {
		var err error
		r, err = scanRequest(tx.QueryRow(ctx, `SELECT `+requestColumns+` FROM sage.guard_grant_requests
 WHERE database_id=$1::uuid AND principal_id=$2 AND capability=$3 AND objects=$4::jsonb
 AND duration_minutes=$5 AND COALESCE(task_id,'')=$6 AND status='pending' AND expires_at>now()
 ORDER BY id LIMIT 1 FOR UPDATE`, t.ID, principal, in.Capability, objects, in.DurationMinutes, in.TaskID))
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if n >= asklimit.Max {
			return asklimit.ErrFull
		}
		r, err = insertRequest(ctx, tx, t.ID, principal, in, status, ttl)
		return err
	})
	return r, err
}
