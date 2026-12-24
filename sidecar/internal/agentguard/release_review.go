package agentguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrReviewChanged requires reading the current decision before any new vote.
var ErrReviewChanged = errors.New("agentguard: refresh the release review")

var validReviewKey = regexp.MustCompile("^[0-9a-f]{64}$")

// ValidReviewKey checks wire syntax. The actual decision is checked under locks.
func ValidReviewKey(key string) bool { return validReviewKey.MatchString(key) }

// Use the same snapshot representation for display and locked admission.
// xmin detects a same-value rewrite. Durable identifiers, timestamps, the
// current publication and policy mode bind the decision independently.
const freezeReviewSQL = `/* pg_sage guard_freezes_list v2 */
 SELECT f.id, f.scope, f.target, f.reason, f.set_by, f.set_at, f.kill_id IS NOT NULL,
        r.id, r.requested_by, r.requested_at, r.expires_at, r.review_scope,
        COALESCE(r.expires_at > clock_timestamp(),false),
        f.scope <> 'principal' OR COALESCE(p.status='frozen',false),
        jsonb_build_array(f.id, f.xmin::text, extract(epoch FROM f.set_at), f.kill_id,
          f.scope,f.target,f.reason,f.set_by,p.xmin::text,extract(epoch FROM p.updated_at),
          p.sponsor_user_id,p.status,
          (SELECT encode(sha256(convert_to(jsonb_agg(jsonb_build_array(
            c.cluster_key,c.login_role,c.broker_role,c.status,c.xmin::text,c.prior_attrs,
            extract(epoch FROM c.rotated_at),extract(epoch FROM c.valid_until))
            ORDER BY c.cluster_key)::text,'UTF8')),'hex')
            FROM sage.guard_cluster_roles c WHERE c.principal_id=p.id))::text,
        jsonb_build_array(r.id,r.xmin::text,r.requested_by_user,r.requested_by,
          extract(epoch FROM r.requested_at),extract(epoch FROM r.expires_at),
          encode(r.review_scope,'hex'))::text
 FROM sage.guard_freezes f
 LEFT JOIN sage.guard_unfreeze_requests r ON r.freeze_id=f.id AND r.status='pending'
 LEFT JOIN sage.guard_principals p ON f.scope='principal' AND p.id=f.target
 WHERE f.cleared_at IS NULL`

type reviewSnapshot struct {
	eligible      bool
	live          bool
	freezeVersion string
	voteVersion   string
	voteID        int64
	voteScope     []byte
}

func scanListedFreeze(row pgx.CollectableRow) (ListedFreeze, error) {
	var f ListedFreeze
	var reqID *int64
	var reqBy *string
	var reqAt, expires *time.Time
	v := &f.version
	if err := row.Scan(&f.ID, &f.Scope, &f.Target, &f.Reason, &f.SetBy, &f.SetAt,
		&f.AfterKill, &reqID, &reqBy, &reqAt, &expires, &v.voteScope, &v.live,
		&v.eligible, &v.freezeVersion, &v.voteVersion); err != nil {
		return f, err
	}
	if reqID != nil {
		v.voteID = *reqID
		if v.live && reqBy != nil && reqAt != nil && expires != nil {
			f.PendingRelease = &PendingRelease{RequestID: *reqID, RequestedBy: *reqBy,
				RequestedAt: *reqAt, ExpiresAt: *expires}
		}
	}
	return f, nil
}

// The first administrator approves a specific freeze. A second administrator
// also reviews the current vote. The wire version changes when it expires,
// including when the pending row itself has not been updated.
func (f *ListedFreeze) bindReview(registration []byte, single bool) []byte {
	v := f.version
	if !v.eligible || len(registration) != sha256.Size {
		return nil
	}
	scope := sha256.Sum256([]byte(fmt.Sprintf("freeze-v1/%x/%t/%s",
		registration, single, v.freezeVersion)))
	if !bytes.Equal(v.voteScope, scope[:]) {
		f.PendingRelease = nil
	}
	key := sha256.Sum256([]byte(fmt.Sprintf("vote-v1/%x/%t/%s", scope, v.live, v.voteVersion)))
	f.ReviewKey = hex.EncodeToString(key[:])
	return scope[:]
}

// Check under all principal, freeze, pending vote and administrator locks.
// An absent freeze cannot grant a legacy single-person release.
func (so *signoff) verifyReview(ctx context.Context, tx pgx.Tx, p *pendingReq) (bool, error) {
	if !ValidReviewKey(so.expected) || so.freeze.id == 0 {
		return false, ErrReviewChanged
	}
	rows, err := tx.Query(ctx, freezeReviewSQL+` AND f.id=$1`, so.freeze.id)
	if err != nil {
		return false, fmt.Errorf("agentguard: checking the freeze: %w", err)
	}
	f, err := pgx.CollectExactlyOneRow(rows, scanListedFreeze)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrReviewChanged
	}
	if err != nil {
		return false, fmt.Errorf("agentguard: reading the freeze: %w", err)
	}
	so.reviewScope = f.bindReview(so.reviewScope, so.single)
	if so.expected != f.ReviewKey || p != nil && p.id != f.version.voteID ||
		p == nil && f.version.voteID != 0 {
		return false, ErrReviewChanged
	}
	return !f.version.live, nil
}
