package agentguard

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Unfreeze and release (§6.10 "after a kill", §6.11). Lifting a freeze
// widens, so it needs people: one admin for an operator freeze; two after
// a kill, the second neither the first nor the principal's sponsor,
// unless agents.single_operator_mode lets one admin do it with a reason.
// The first admin's call records a pending request; the second admin's
// call (within the approval TTL) applies it. Every unfreeze restores the
// roles' prior attributes and rotates each broker credential, through
// Executor.Apply as guard_unfreeze (not narrowing: the emergency stop and
// the trust level bind it).

// UnfreezeRequest is POST /api/v1/agents/{id}/unfreeze by a signed-in
// admin (ActorUserID is the sage.users id).
type UnfreezeRequest struct {
	ReviewKey   string
	Session     *ReleaseSession `json:"-"`
	PrincipalID string
	Reason      string
	Actor       string
	ActorUserID int
}

// Validate checks the request's shape.
func (r UnfreezeRequest) Validate() error {
	if !ValidID(r.PrincipalID) {
		return invalid("principal id %q is not valid", r.PrincipalID)
	}
	return checkApprover(r.Reason, r.Actor, r.ActorUserID)
}

func checkApprover(reason, actor string, userID int) error {
	if err := checkText("reason", reason, 0, maxReasonLen); err != nil {
		return err
	}
	if err := checkText("actor", actor, 1, maxActorLen); err != nil {
		return err
	}
	if userID <= 0 {
		return fmt.Errorf("%w: a signed-in admin must unfreeze", ErrApprovalRequired)
	}
	return nil
}

// ReleaseRequest lifts a fleet (scope all) or database flag a kill set.
type ReleaseRequest struct {
	ReviewKey   string
	Session     *ReleaseSession `json:"-"`
	Scope       KillScope
	Database    string
	Reason      string
	Actor       string
	ActorUserID int
}

// Validate checks the request's shape.
func (r ReleaseRequest) Validate() error {
	switch r.Scope {
	case KillScopeAll:
		if r.Database != "" {
			return invalid("scope all takes no database")
		}
	case KillScopeDatabase:
		if err := checkText("database", r.Database, 1, 200); err != nil {
			return err
		}
	default:
		return invalid("scope %q must be all or database", r.Scope)
	}
	return checkApprover(r.Reason, r.Actor, r.ActorUserID)
}

// UnfreezeResult is what an unfreeze or release call did.
type UnfreezeResult struct {
	Unresolved     bool              `json:"unresolved,omitempty"`
	Recontained    bool              `json:"recontained,omitempty"`
	Applied        bool              `json:"applied"`
	Pending        bool              `json:"pending"`
	RequestID      int64             `json:"request_id,omitempty"`
	RequestedBy    string            `json:"requested_by,omitempty"`
	Quorum         int               `json:"quorum"`
	SingleOperator bool              `json:"single_operator,omitempty"`
	Clusters       []UnfreezeCluster `json:"clusters,omitempty"`
}

// UnfreezeCluster is the guard_unfreeze action on one cluster.
type UnfreezeCluster struct {
	ClusterKey string     `json:"cluster_key"`
	ActionID   int64      `json:"action_id"`
	Rotated    bool       `json:"rotated"`
	Restored   PriorAttrs `json:"restored"`
}

// openFreeze is the open guard_freezes row being lifted.
type openFreeze struct {
	id     int64
	killed bool
	scope  string
	target string
}

// signoff is the people check of one lift.
type signoff struct {
	expected    string
	reviewScope []byte
	users       pgx.Tx
	session     *ReleaseSession
	freeze      openFreeze
	quorum      int
	single      bool
	sponsor     *int
	reason      string
	actor       string
	userID      int
}

// Unfreeze lifts a principal's freeze.
func (s *Switch) Unfreeze(ctx context.Context, req UnfreezeRequest) (UnfreezeResult, error) {
	if err := req.Validate(); err != nil {
		return UnfreezeResult{}, err
	}
	pool := s.store.Pool()
	if pool == nil {
		return UnfreezeResult{}, ErrUnavailable
	}
	p, err := s.store.Get(ctx, req.PrincipalID)
	if err != nil {
		return UnfreezeResult{}, err
	}
	if !p.Frozen() {
		return UnfreezeResult{}, fmt.Errorf("%w: principal %s is %s", ErrNotFrozen, p.ID,
			p.Status)
	}
	return s.withReleaseScope(ctx, "principal", p.ID, func(key []byte) (UnfreezeResult, error) {
		return s.unfreezePrincipal(ctx, p, req, key)
	})
}

func (s *Switch) unfreezePrincipal(ctx context.Context, p Principal,
	req UnfreezeRequest, key []byte) (UnfreezeResult, error) {
	review, err := s.releaseSnapshot(ctx)
	if err != nil {
		return UnfreezeResult{}, err
	}
	var res UnfreezeResult
	err = s.releaseTransaction(ctx, req.Session, func(tx, users pgx.Tx) error {
		var txErr error
		res, txErr = review.unfreezeInTx(ctx, tx, users, p, req, key)
		return txErr
	})
	if err != nil {
		return review.incompleteUnfreeze(ctx, req, res, err)
	}
	return res, nil
}

func (s *Switch) unfreezeInTx(ctx context.Context, tx, users pgx.Tx, p Principal,
	req UnfreezeRequest, key []byte) (UnfreezeResult, error) {
	if err := lockFrozenPrincipal(ctx, tx, &p); err != nil {
		return UnfreezeResult{}, err
	}
	fr, err := lockOpenFreeze(ctx, tx, "principal", p.ID)
	if err != nil {
		return UnfreezeResult{}, err
	}
	roles, err := lockedReleaseRoles(ctx, tx, p.ID)
	if err != nil {
		return UnfreezeResult{}, err
	}
	so := s.signoffFor(fr, req.Reason, req.Actor, req.ActorUserID)
	so.sponsor = p.SponsorUserID
	so.reviewScope, so.expected = key, req.ReviewKey
	so.users, so.session = users, req.Session
	res, proceed, err := s.signOff(ctx, tx, so)
	if err != nil {
		return UnfreezeResult{}, err
	}
	plan, err := s.unfreezePlan(ctx, tx, roles)
	if err != nil {
		return UnfreezeResult{}, err
	}
	if !proceed {
		return res, nil
	}
	if err := s.reviewCapacity(plan, req.Session); err != nil {
		return res, err
	}
	return s.restoreRelease(ctx, tx, req, plan, so, res)
}

func (s *Switch) restoreRelease(ctx context.Context, tx pgx.Tx, req UnfreezeRequest,
	plan []unfreezeRun, so signoff, res UnfreezeResult) (UnfreezeResult, error) {
	for _, run := range plan {
		bounded, cancel := context.WithTimeout(ctx, s.cfg.VerifyTimeout+s.cfg.LockTimeout)
		c, err := run.apply(bounded, s, req, res.RequestID)
		cancel()
		if c.ClusterKey != "" {
			res.Clusters = append(res.Clusters, c)
		}
		if err != nil {
			return res, err
		}
	}
	if err := liftFreeze(ctx, tx, so, res.RequestID); err != nil {
		return res, err
	}
	err := releaseWritten(tx.QueryRow(ctx, `/* pg_sage guard_unfreeze v1 */
        UPDATE sage.guard_principals SET status = 'active', frozen_reason = '',
            updated_at = clock_timestamp() WHERE id = $1 AND status = 'frozen'
        RETURNING id=$1 AND status='active' AND frozen_reason=''`, req.PrincipalID), "activation")
	if err != nil {
		return res, err
	}
	res.Applied, res.Pending = true, false
	return res, nil
}

// Release lifts a fleet or database flag.
func (s *Switch) Release(ctx context.Context, req ReleaseRequest) (UnfreezeResult, error) {
	if err := req.Validate(); err != nil {
		return UnfreezeResult{}, err
	}
	scope, target := "fleet", ""
	if req.Scope == KillScopeDatabase {
		scope, target = "database", req.Database
	}
	return s.withReleaseScope(ctx, scope, target, func(key []byte) (UnfreezeResult, error) {
		return s.releaseFlag(ctx, req, scope, target, key)
	})
}

func (s *Switch) releaseFlag(ctx context.Context, req ReleaseRequest, scope, target string,
	key []byte) (UnfreezeResult, error) {
	var res UnfreezeResult
	err := s.releaseTransaction(ctx, req.Session, func(tx, users pgx.Tx) error {
		fr, err := lockOpenFreeze(ctx, tx, scope, target)
		if err != nil {
			return err
		}
		fr.killed = true // a flag is only set by a kill: always two people
		so := s.signoffFor(fr, req.Reason, req.Actor, req.ActorUserID)
		so.users, so.session = users, req.Session
		so.reviewScope, so.expected = key, req.ReviewKey
		var proceed bool
		if res, proceed, err = s.signOff(ctx, tx, so); err != nil || !proceed {
			return err
		}
		res.Applied, res.Pending = true, false
		return liftFreeze(ctx, tx, so, res.RequestID)
	})
	if err != nil && !res.Applied && !res.Pending {
		return UnfreezeResult{}, err
	}
	if err != nil {
		res.Applied, res.Pending, res.Unresolved = false, false, true
	}
	return res, err
}

func (s *Switch) signoffFor(fr openFreeze, reason, actor string, userID int) signoff {
	so := signoff{freeze: fr, quorum: 1, reason: reason, actor: actor, userID: userID}
	if fr.killed {
		so.quorum = 2
		if s.cfg.SingleOperatorMode {
			so.quorum, so.single = 1, true
		}
	}
	return so
}

func lockFrozenPrincipal(ctx context.Context, tx pgx.Tx, p *Principal) error {
	id := p.ID
	var status string
	err := tx.QueryRow(ctx, `/* pg_sage guard_unfreeze v1 */
		SELECT status,sponsor_user_id FROM sage.guard_principals WHERE id=$1 FOR UPDATE`, id).
		Scan(&status, &p.SponsorUserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: principal %s", ErrNotFound, id)
	}
	if err != nil {
		return fmt.Errorf("agentguard: locking principal %s: %w", id, err)
	}
	if status != string(StatusFrozen) {
		return fmt.Errorf("%w: principal %s is %s", ErrNotFrozen, id, status)
	}
	return nil
}

// Every widening action needs the open freeze the operator reviewed.
func lockOpenFreeze(ctx context.Context, tx pgx.Tx, scope, target string) (openFreeze, error) {
	fr := openFreeze{scope: scope, target: target}
	var killID *int64
	err := tx.QueryRow(ctx, `/* pg_sage guard_unfreeze v1 */
		SELECT id, kill_id FROM sage.guard_freezes
		WHERE scope = $1 AND target = $2 AND cleared_at IS NULL FOR UPDATE`, scope, target).
		Scan(&fr.id, &killID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fr, fmt.Errorf("%w: no open %s freeze %q", ErrNotFrozen, scope, target)
	case err != nil:
		return fr, fmt.Errorf("agentguard: locking the %s freeze: %w", scope, err)
	}
	fr.killed = killID != nil
	return fr, nil
}

// signOff records or completes the people check. proceed is true when the
// caller completes the quorum; otherwise res is the pending request.
func (s *Switch) signOff(ctx context.Context, tx pgx.Tx, so signoff) (UnfreezeResult, bool,
	error) {
	res := UnfreezeResult{Quorum: so.quorum, SingleOperator: so.single}
	if so.single && so.reason == "" {
		return res, false, invalid("single-operator mode needs a reason for the review queue")
	}
	pend, err := pendingRequest(ctx, tx, so.freeze.id)
	if err != nil {
		return res, false, err
	}
	active, err := so.activeAdmin(ctx, so.userID, so.actor, time.Time{}, true)
	if err != nil {
		return res, false, err
	}
	pend, err = so.currentRequest(ctx, tx, pend)
	if err != nil {
		return res, false, err
	}
	if pend != nil && pend.userID != so.userID && so.sponsor != nil && *so.sponsor == so.userID {
		return res, false, ErrSponsorCannotApprove
	}
	if !active {
		return res, false, fmt.Errorf("%w: a current admin must approve", ErrApprovalRequired)
	}
	if so.quorum == 1 {
		return res, true, nil
	}
	if pend == nil || pend.userID == so.userID {
		if pend == nil {
			if pend, err = s.newRequest(ctx, tx, so); err != nil {
				return res, false, err
			}
		}
		res.Pending, res.RequestID, res.RequestedBy = true, pend.id, pend.by
		return res, false, nil
	}
	res.RequestID, res.RequestedBy = pend.id, pend.by
	return res, true, nil
}

type pendingReq struct {
	scope     []byte
	requested time.Time
	id        int64
	by        string
	userID    int
}

// Lock first, then verify both administrators before testing the deadline.
func pendingRequest(ctx context.Context, tx pgx.Tx, freezeID int64) (*pendingReq, error) {
	var p pendingReq
	err := tx.QueryRow(ctx, `/* pg_sage guard_unfreeze v1 */
		SELECT id, requested_by, requested_by_user, requested_at, review_scope
		FROM sage.guard_unfreeze_requests WHERE freeze_id = $1 AND status = 'pending'
		FOR UPDATE`, freezeID).Scan(&p.id, &p.by, &p.userID, &p.requested, &p.scope)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("agentguard: reading the pending unfreeze: %w", err)
	}
	return &p, nil
}

func (s *Switch) newRequest(ctx context.Context, tx pgx.Tx, so signoff) (*pendingReq,
	error) {
	p := pendingReq{by: so.actor, userID: so.userID}
	var saved bool
	err := tx.QueryRow(ctx, `/* pg_sage guard_unfreeze v1 */
		INSERT INTO sage.guard_unfreeze_requests (scope, target, freeze_id, requested_by,
			requested_by_user, reason, requested_at, expires_at, review_scope)
		VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp(),
			clock_timestamp() + make_interval(secs => $7), $8)
		RETURNING id, scope=$1 AND target=$2 AND freeze_id=$3
            AND requested_by=$4 AND requested_by_user=$5 AND reason=$6
            AND status='pending' AND expires_at>requested_at
            AND review_scope IS NOT DISTINCT FROM $8`,
		so.freeze.scope, so.freeze.target, so.freeze.id, so.actor, so.userID,
		so.reason, s.cfg.ApprovalTTL.Seconds(), so.reviewScope).Scan(&p.id, &saved)
	if err != nil {
		return nil, fmt.Errorf("agentguard: recording the unfreeze request: %w", err)
	}
	if !saved || p.id <= 0 {
		return nil, errors.New("agentguard: request not recorded")
	}
	return &p, nil
}

// liftFreeze clears the freeze and closes its request.
func liftFreeze(ctx context.Context, tx pgx.Tx, so signoff, requestID int64) error {
	by := so.actor
	if so.single {
		by += " (single operator: " + so.reason + ")"
	}
	err := releaseWritten(tx.QueryRow(ctx, `/* pg_sage guard_unfreeze v1 */
        UPDATE sage.guard_freezes SET cleared_at = clock_timestamp(), cleared_by = left($2, 2000)
        WHERE id = $1 AND cleared_at IS NULL
        RETURNING id=$1 AND cleared_at IS NOT NULL AND cleared_by=left($2,2000)`,
		so.freeze.id, by), "release")
	if err != nil || requestID <= 0 {
		return err
	}
	return releaseWritten(tx.QueryRow(ctx, `/* pg_sage guard_unfreeze v1 */
        UPDATE sage.guard_unfreeze_requests SET status = 'applied', approved_by = $2,
            approved_by_user = $3, decided_at = clock_timestamp()
        WHERE id = $1 AND status = 'pending' AND freeze_id=$4
        RETURNING id=$1 AND status='applied' AND approved_by=$2 AND approved_by_user=$3
            AND decided_at IS NOT NULL AND freeze_id=$4`,
		requestID, so.actor, so.userID, so.freeze.id), "approval")
}

// PostgreSQL can report an affected row while a trigger retained old values.
// Require the recorded state before acknowledging any step of the release.
func releaseWritten(row pgx.Row, transition string) error {
	var saved bool
	err := row.Scan(&saved)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("agentguard: %s not recorded: %w", transition, err)
	}
	if !saved {
		return fmt.Errorf("agentguard: %s not recorded", transition)
	}
	return nil
}
