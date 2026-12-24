package clone

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// An accepted claim is durable before a slow provider call. The second
// gate below locks that exact claim, skipping another in-flight owner. A
// crash releases the lock, leaving a destroying receipt for another pass.
const lockClaimSQL = `/* pg_sage lock_claim v1 */
SELECT id FROM sage.clone_instances
WHERE id=$1 AND deployment_id=$2::uuid AND adapter=$3 AND scope=$4
  AND name=$5 AND ref=$6 AND status='destroying' AND updated_at=$7
FOR UPDATE SKIP LOCKED`

// Another live receipt can use this provider ref across purposes or even
// deployments sharing a provider scope. A newer completed receipt also
// invalidates this older claimant's assumption of exclusive ownership.
const reusedRefSQL = `/* pg_sage reused_ref v1 */
SELECT EXISTS (
	SELECT 1 FROM sage.clone_instances
	WHERE adapter=$1 AND scope=$2 AND ref=$3 AND id <> $4
	  AND (id > $4 OR status IN ('ready','creating','create_uncertain','destroying'))
)`

const claimLiveSQL = `/* pg_sage claim_live_clone v1 */
UPDATE sage.clone_instances SET status='destroying', updated_at=clock_timestamp()
WHERE id=$1 AND ref=$2 AND adapter=$3 AND scope=$4 AND status='ready'
  AND purpose=$5 AND holder_id=$6 AND deployment_id=$7::uuid AND name=$8
RETURNING ` + receiptColumns

type liveReceipt struct {
	id               int64
	deployment, name string
}

func (s *ReceiptStore) claimLive(ctx context.Context, owner liveReceipt, ref string,
	cfg ReceiptingConfig) (Receipt, error) {
	if s == nil || s.pool == nil {
		return Receipt{}, ErrNoReceiptStore
	}
	r, err := scanReceipt(s.pool.QueryRow(ctx, claimLiveSQL, owner.id, ref,
		cfg.Adapter, cfg.Scope, cfg.Purpose, cfg.Holder, owner.deployment, owner.name))
	if errors.Is(err, pgx.ErrNoRows) {
		return Receipt{}, s.stateError(ctx, owner.id)
	}
	if err != nil {
		return Receipt{}, fmt.Errorf("claim live receipt %d: %w", owner.id, err)
	}
	return r, nil
}

var (
	errClaimLost       = errors.New("clone: another worker took or finished the cleanup claim")
	errCleanupIdentity = errors.New("clone: ownership changed or cannot be verified, no delete sent")
	errCleanupRead     = errors.New("clone: unable to verify cleanup state, no delete sent")
)

func lockClaim(ctx context.Context, tx pgx.Tx, r Receipt) error {
	var id int64
	err := tx.QueryRow(ctx, lockClaimSQL, r.ID, r.DeploymentID, r.Adapter, r.Scope, r.Name,
		r.Ref, r.UpdatedAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return errClaimLost
	}
	if err != nil {
		return err
	}
	return checkCompetingReceipts(ctx, tx, r)
}

func checkCompetingReceipts(ctx context.Context, tx pgx.Tx, r Receipt) error {
	var reused bool
	row := tx.QueryRow(ctx, reusedRefSQL, r.Adapter, r.Scope, r.Ref, r.ID)
	if err := row.Scan(&reused); err != nil {
		return err
	}
	if reused {
		return errCleanupIdentity
	}
	return checkPendingNames(ctx, tx, r)
}

// A delayed Create can return after the reaper already found and
// destroyed its clone. Only the original, still unbound receipt allows
// immediate fallback cleanup. A negative lookup at expiry can precede
// a genuine late creation. Never reopen that closed receipt for retries.
const lockUnboundSQL = `/* pg_sage lock_unbound_clone v1 */
SELECT status FROM sage.clone_instances
WHERE id=$1 AND deployment_id=$2::uuid AND adapter=$3 AND scope=$4
  AND name=$5 AND purpose=$6 AND holder_id=$7 AND ref IS NULL
  AND (status='creating' OR (status='failed' AND expires_at<=now()))
FOR UPDATE`

func (s *ReceiptStore) cleanupUnbound(ctx context.Context, p Provider, r Receipt, c Clone) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, lockUnboundSQL, r.ID, r.DeploymentID, r.Adapter,
			r.Scope, r.Name, r.Purpose, r.HolderID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return errClaimLost
		}
		if err != nil {
			return err
		}
		r.Ref = c.ID
		if err := checkCompetingReceipts(ctx, tx, r); err != nil {
			return err
		}
		if err := deleteClaim(ctx, p, r, c, ownerRelease); err != nil {
			return err
		}
		if status == StatusCreating {
			_, err = scanReceipt(tx.QueryRow(ctx, markCreateFailedSQL, r.ID, StatusFailed))
		}
		return err
	})
}

type pendingReceiptReader interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// A pending receipt has no ref yet. It can still claim the same generated
// name, including when the full random receipt names differ. Use the exact
// Go naming rule (also handles old, manually assigned names).
func checkPendingNames(ctx context.Context, db pendingReceiptReader, r Receipt) error {
	rows, err := db.Query(ctx, `SELECT name FROM sage.clone_instances
		WHERE adapter=$1 AND scope=$2 AND purpose=$3 AND id<>$4
		  AND status IN ('creating','create_uncertain') AND ref IS NULL
		LIMIT $5`, r.Adapter, r.Scope, r.Purpose, r.ID, MaxExpiredPerPass+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	name := ResourceName(r)
	for n := 0; rows.Next(); n++ {
		if n >= MaxExpiredPerPass {
			return errCleanupRead
		}
		var other Receipt
		other.Purpose = r.Purpose
		if err := rows.Scan(&other.Name); err != nil {
			return err
		}
		if name == ResourceName(other) {
			return errCleanupIdentity
		}
	}
	return rows.Err()
}

type cleanupOrigin int

const (
	ownerRelease cleanupOrigin = iota
	reaperClaim
	recoveredByName
)

func (s *ReceiptStore) finishCleanup(ctx context.Context, p Provider, r Receipt,
	target Clone, origin cleanupOrigin) (Receipt, error) {
	if target.ID == "" || target.ID != r.Ref {
		return Receipt{}, errCleanupIdentity
	}
	var done Receipt
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := lockClaim(ctx, tx, r); err != nil {
			return err
		}
		if err := deleteClaim(ctx, p, r, target, origin); err != nil {
			return err
		}
		var err error
		done, err = scanReceipt(tx.QueryRow(ctx, markDestroyedSQL, r.ID))
		return err
	})
	if err != nil {
		return Receipt{}, err
	}
	return done, nil
}

// Receipt constraints travel with the existing provider request. They
// can only narrow its final ownership checks, never grant permission.
type cleanupConstraintKey struct{}
type cleanupConstraint struct {
	name    string
	pending bool
}

func deleteClaim(ctx context.Context, p Provider, r Receipt, target Clone,
	origin cleanupOrigin) error {
	reader := cleanupReaderFor(p)
	guard := cleanupConstraint{name: ResourceName(r)}
	if reader != nil {
		switch inspectCleanup(ctx, reader, r) {
		case cleanupAbsent, cleanupDeleting:
			return nil
		case cleanupPresent:
		case cleanupPendingCreate:
			// Only the existing recovery path for a still-provisioning
			// Cloud SQL clone may encounter a pre-label resource.
			if origin != recoveredByName {
				return errCleanupIdentity
			}
			guard.pending = true
		case cleanupConflict:
			return errCleanupIdentity
		default:
			return errCleanupRead
		}
	}
	ctx = context.WithValue(ctx, cleanupConstraintKey{}, guard)
	destroyCtx := ctx
	if origin != ownerRelease {
		var cancel context.CancelFunc
		destroyCtx, cancel = context.WithTimeout(ctx, cleanupTimeout)
		defer cancel()
	}
	err := p.Destroy(destroyCtx, target)
	if err != nil && reader != nil && uncertainCreate(err) && ctx.Err() == nil {
		// A lost reply may be a successful delete. Only a by-ID provider
		// NOT FOUND verifies that. Never infer it from a list or a timeout.
		if inspectCleanup(ctx, reader, r) == cleanupAbsent {
			return nil
		}
	}
	return err
}

// Provider diagnostics can contain identifiers, credentials, or labels.
// Preserve errors.Is and errors.As while keeping logged text fixed.
type cleanupFailure struct {
	operation string
	cause     error
}

func (e cleanupFailure) Unwrap() error { return e.cause }
func (e cleanupFailure) Error() string {
	return "clone: " + e.operation + " failed, check the provider and receipt before retrying"
}

const cleanupProbeTimeout = 5 * time.Second
