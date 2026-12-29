package rca

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/signalid"
)

// A damaged open wait must not poison unrelated families or produce a
// duplicate wait after hydration. Recheck only those rows on the next
// qualified wait. An operator can repair or resolve one without a restart.
func (e *Engine) waitRowsReady(ctx context.Context) bool {
	e.mu.Lock()
	hasInvalid := len(e.invalidWaitIDs) != 0
	e.mu.Unlock()
	if !hasInvalid {
		return true
	}
	e.cycleMu.Lock()
	defer e.cycleMu.Unlock()
	e.mu.Lock()
	ids, name, pool := e.invalidWaitIDs, e.databaseName, e.store
	e.mu.Unlock()
	if len(ids) == 0 {
		return true
	}
	const recheckSQL = openIncidentSQL + `
	    AND id = ANY($1::uuid[])
	    AND (database_name = $2 OR database_name IS NULL OR database_name = '')`
	repaired, invalid, err := loadOpenIncidents(ctx, pool, recheckSQL, ids, name)
	if err != nil {
		e.logFn("warn", "rca: recheck invalid wait revisions: %v", err)
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.mergeHydrated(repaired, name)
	e.invalidWaitIDs = invalid
	return len(invalid) == 0
}

// Hydration, INSERT and UPDATE return the same predecessor for one wait.
// Compare the evidence and lifecycle fields owned by the incident writer.
// Narration is written independently. Using xmin here would discard a real
// change whenever a model completed its summary between detector polls.
// Epoch timestamps avoid differences between session time zones.
const waitVersionSQL = `CASE WHEN '` + signalid.SRELWLockContention + `' = ANY(signal_ids)
    THEN jsonb_build_array(database_name, source, signal_ids, affected_objects,
        extract(epoch FROM last_detected_at), severity, root_cause, causal_chain,
        occurrence_count, extract(epoch FROM escalated_at),
        recommended_sql, rollback_sql, action_risk)::text
    ELSE '' END`

// An unacknowledged insert has no matching predecessor and must adopt
// the existing row before updating it. Other signal families opt out.
func waitPredecessor(inc *Incident) *string {
	if containsSignal(inc.SignalIDs, signalid.SRELWLockContention) {
		return &inc.waitVersion
	}
	return nil
}

// A peer changed a still-open wait. Adopt its complete observation without
// acknowledging or notifying the stale writer's proposed change.
func readPeerWait(ctx context.Context, pool *pgxpool.Pool, res persistResult) (
	persistResult, error) {
	const query = openIncidentSQL + " AND id=$1"
	inc, err := scanHydratedIncident(pool.QueryRow(ctx, query, res.id))
	if errors.Is(err, pgx.ErrNoRows) {
		return res, fmt.Errorf("wait changed again while reading peer update: %w", err)
	}
	if err != nil {
		return res, fmt.Errorf("read peer wait evidence: %w", err)
	}
	if waitPredecessor(&inc) == nil {
		return res, errors.New("peer update replaced the wait signal")
	}
	res.peerWait = &inc
	res.fingerprint = storedFingerprint(&inc)
	return res, nil
}
