package api

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/fleet"
)

func (s pgInboxSeen) databaseVisit(ctx context.Context, user *auth.User, name string,
	mark *visitMarkInput) (databaseVisit, error) {
	out := databaseVisit{Database: name}
	opts := pgx.TxOptions{}
	if mark == nil {
		opts = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	}
	// Publication uses this same reservation. A replacement is either
	// visible when we compare the scope or waits for the transaction.
	err := s.mgr.WithLifecycle(ctx, func(*fleet.LifecycleMutation) error {
		inst, identity, err := s.visitTarget(name)
		if err != nil {
			return err
		}
		return pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout='750ms';
				SET LOCAL lock_timeout='150ms'`); err != nil {
				return err
			}
			actor, err := visitActor(ctx, tx, user, name, mark != nil)
			if err != nil {
				return err
			}
			revision, err := identity.bind(ctx, tx, mark != nil)
			if err != nil {
				return err
			}
			revision += "." + actor.role + "." + actor.grantRole + "." + actor.grantRevision
			key, scope, err := identity.keys(inst, revision, user.ID, actor.created)
			if err != nil {
				return err
			}
			out.ScopeID = scope
			if mark != nil && mark.scope != scope {
				return errVisitChanged
			}
			out.Seen, err = visitTimeFor(ctx, tx, user.ID, identity.ID, key, mark)
			return err
		})
	})
	return out, err
}

// Bind the open tab to current authority, independently of the durable visit.
// An unrelated database grant must not consume or invalidate this tab.
type visitAuthority struct {
	created       time.Time
	role          string
	grantRole     string
	grantRevision string
}

// The durable role and account must still match the signed-in actor. For
// writes, lock the account before checking grants so a concurrent new grant
// cannot narrow a previously unscoped user between authorization and commit.
func visitActor(ctx context.Context, tx pgx.Tx, user *auth.User, name string,
	mark bool) (visitAuthority, error) {
	actor := visitAuthority{role: user.Role}
	sql := `SELECT created_at FROM sage.users WHERE id=$1 AND role=$2
		AND disabled_at IS NULL AND NOT must_change_password AND isfinite(created_at)`
	if mark {
		sql += " FOR UPDATE"
	}
	if err := tx.QueryRow(ctx, sql, user.ID, user.Role).Scan(&actor.created); err != nil {
		return actor, err
	}
	if !auth.IsValidRole(user.Role) ||
		!user.CreatedAt.IsZero() && !user.CreatedAt.Equal(actor.created) {
		return actor, pgx.ErrNoRows
	}
	if databaseAuthzFrom(ctx) == nil || user.Role == auth.RoleAdmin {
		return actor, nil
	}
	// Visibility is unrestricted with zero grants. Otherwise the named
	// grant must still exist. Lock it against revocation during a write.
	sql = `SELECT database_name=$2 AS visible,role,xmin::text FROM sage.user_database_grants
		WHERE user_id=$1 ORDER BY visible DESC LIMIT 1`
	if mark {
		sql += " FOR SHARE"
	}
	var allowed bool
	err := tx.QueryRow(ctx, sql, user.ID, name).Scan(&allowed, &actor.grantRole, &actor.grantRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return actor, nil
	}
	if err == nil && !allowed {
		err = pgx.ErrNoRows
	}
	return actor, err
}

const readDatabaseVisit = `SELECT seen_at FROM sage.inbox_database_seen
	WHERE user_id=$1 AND slot=$2 AND identity_hash=$3`

// The same registration keeps its latest time across tabs. If an existing
// id targets a different endpoint, start its single slot over on first mark.
const writeDatabaseVisit = `INSERT INTO sage.inbox_database_seen AS v
	(user_id,database_id,identity_hash,seen_at) VALUES ($1,NULLIF($2::int,0),$3,$4)
	ON CONFLICT (user_id,slot) DO UPDATE SET
		identity_hash=excluded.identity_hash,
		seen_at=CASE WHEN v.identity_hash=excluded.identity_hash
			THEN greatest(v.seen_at,excluded.seen_at) ELSE excluded.seen_at END
	RETURNING seen_at`

func visitTimeFor(ctx context.Context, tx pgx.Tx, user, slot int, key []byte,
	mark *visitMarkInput) (*time.Time, error) {
	var seen time.Time
	var err error
	if mark == nil {
		err = tx.QueryRow(ctx, readDatabaseVisit, user, slot, key).Scan(&seen)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
	} else {
		err = tx.QueryRow(ctx, writeDatabaseVisit, user, slot, key, mark.at).Scan(&seen)
	}
	if err != nil {
		return nil, err
	}
	return utcPtr(&seen), nil
}
