package fleet

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/executor"
)

// A release never trusts the sidecar wall clock. The transaction that created
// the row and its database timestamp must both match. This also distinguishes
// successive SQL stops that happen to carry the same actor and timestamp.
func sameStopVersion(a, b executor.EmergencyStopState) bool {
	return a.Stopped && b.Stopped && a.TxID != "" && a.TxID == b.TxID &&
		a.UpdatedAt.Equal(b.UpdatedAt) && a.UpdatedBy == b.UpdatedBy
}

func (m *DatabaseManager) reviewedVersion(inst *DatabaseInstance) executor.EmergencyStopState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if inst.stopsPending != 0 || inst.stopUnsaved {
		return executor.EmergencyStopState{}
	}
	return inst.durableStop
}

// Check the complete set before the first durable change. A writer can still
// arrive later, so each database rechecks its own row under lock below.
func (m *DatabaseManager) preflightRelease(
	ctx context.Context, targets []*DatabaseInstance,
) error {
	if len(targets) <= 1 || m.persistStop != nil {
		return nil
	}
	for _, inst := range targets {
		if inst.Executor == nil {
			continue
		}
		actual, err := m.readStopState(ctx, inst)
		if err != nil {
			return err
		}
		if !sameStopVersion(m.reviewedVersion(inst), actual) {
			return ErrResumeChanged
		}
	}
	return nil
}

// A caller holds transitionMu and the lifecycle reservation. The member
// transactions are independent. Preserve the fleet latch if any write fails.
func (m *DatabaseManager) releaseReviewed(
	ctx context.Context, targets []*DatabaseInstance, actor string, liftFleet bool,
) (int, error) {
	if err := m.preflightRelease(ctx, targets); err != nil {
		return 0, err
	}
	failed := map[string]error{}
	for _, inst := range targets {
		if inst.Executor == nil {
			continue
		}
		if err := m.releaseMember(ctx, inst, actor, liftFleet); err != nil {
			failed[inst.Name] = err
		}
	}
	if liftFleet && len(failed) == 0 {
		m.persistFleetKey(false, actor, failed)
	}
	return m.publishResume(targets, actor, liftFleet, failed)
}

func (m *DatabaseManager) releaseMember(
	ctx context.Context, inst *DatabaseInstance, actor string, liftFleet bool,
) error {
	if m.persistStop != nil { // in-memory persistence hook
		scope := scopeKeep
		if liftFleet {
			scope = scopeClear
		}
		return m.persistMember(inst, false, actor, scope)
	}
	v := m.reviewedVersion(inst)
	if inst.Pool == nil || !v.Stopped || v.TxID == "" || v.UpdatedAt.IsZero() {
		return ErrResumeChanged
	}
	ctx, cancel := context.WithTimeout(ctx, emergencyStopPersistTimeout)
	defer cancel()
	return pgx.BeginFunc(ctx, inst.Pool, func(tx pgx.Tx) error {
		if err := lockReviewedStop(ctx, tx, v); err != nil {
			return err
		}
		if liftFleet {
			err := writeConfigFlag(ctx, tx, FleetScopeKey, fleetScopeDatabase, actor)
			if err != nil {
				return err
			}
		}
		return writeConfigFlag(ctx, tx, "emergency_stop", "false", actor)
	})
}

// PostgreSQL rechecks the predicate after a concurrent updater commits.
// Keep the lock through both audited writes, including the fleet scope.
func lockReviewedStop(ctx context.Context, tx pgx.Tx, v executor.EmergencyStopState) error {
	var matched bool
	err := tx.QueryRow(ctx, `/* pg_sage */ SELECT true FROM sage.config
		WHERE key = 'emergency_stop' AND COALESCE(database_id, 0) = 0
		AND value = 'true' AND xmin::text = $1 AND updated_at = $2
		AND COALESCE(updated_by, '') = $3 FOR UPDATE`,
		v.TxID, v.UpdatedAt, v.UpdatedBy).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrResumeChanged
	}
	return err
}
