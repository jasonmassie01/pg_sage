// Package asklimit serializes a principal's typed asks on one database.
package asklimit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const Max = 10

var ErrFull = errors.New("ten requests still need a decision")

type scope struct{ principal, actor string }
type scopeKey struct{}

func Bind(ctx context.Context, principal, actor string) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope{principal, actor})
}
func Bound(ctx context.Context) bool {
	s, _ := ctx.Value(scopeKey{}).(scope)
	return s.actor != ""
}

func Reserve(ctx context.Context, pool *pgxpool.Pool, apply func(pgx.Tx, int) error) error {
	if pool == nil || apply == nil || !Bound(ctx) {
		return errors.New("missing request owner or storage")
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		n, err := Count(ctx, tx)
		if err != nil {
			return err
		}
		// Look up a duplicate in the same transaction before refusing a new ask.
		return apply(tx, n)
	})
}

// Count locks before taking a READ COMMITTED snapshot. Expired decisions release their slot.
func Count(ctx context.Context, tx pgx.Tx) (int, error) {
	s, _ := ctx.Value(scopeKey{}).(scope)
	if s.actor == "" || tx == nil {
		return 0, errors.New("missing request identity or transaction")
	}
	owner := s.principal
	if owner == "" {
		owner = s.actor
	}
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "ask:"+owner)
	if err != nil {
		return 0, fmt.Errorf("serialize requests: %w", err)
	}
	var n int
	err = tx.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM sage.action_queue WHERE proposed_via='agent'
   AND COALESCE(NULLIF(principal_id,''),proposed_by)=$1
   AND status IN ('pending','scheduled','approved','executing')
   AND (expires_at IS NULL OR expires_at>now())) +
  (SELECT count(*) FROM sage.guard_grant_requests WHERE principal_id=$2
   AND status='pending' AND expires_at>now()) +
  (SELECT count(*) FROM sage.facts WHERE source='agent' AND proposed_by=$3
   AND status='proposed' AND (expires_at IS NULL OR expires_at>now()))`,
		owner, s.principal, s.actor).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count waiting requests: %w", err)
	}
	return n, nil
}
