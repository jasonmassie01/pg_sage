package recommendation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The approval covers a physical target and one observation window. A change
// in the measured size or the number of days in that window is a refresh.
func addIndexEvidence(dst, evidence map[string]any) {
	for _, key := range []string{
		"database_oid", "table_oid", "drop_index_oid", "keep_index_oid", "keep_index",
		"usage_evidence", "stats_epoch", "unused_since", "last_idx_scan", "partitioned_index",
		"index_def", "drop_def", "keep_def", "subset_def", "superset_def", "manual_sql",
	} {
		if value, ok := evidence[key]; ok {
			dst[key] = value
		}
	}
}

// SameIndexObservation compares persisted evidence with this observation,
// preserving JSON types and the exact numeric spelling of historical OIDs.
func SameIndexObservation(stored []byte, evidence map[string]any) bool {
	decoder := json.NewDecoder(bytes.NewReader(stored))
	decoder.UseNumber()
	var old map[string]any
	if err := decoder.Decode(&old); err != nil {
		return false
	}
	before, after := map[string]any{}, map[string]any{}
	addIndexEvidence(before, old)
	addIndexEvidence(after, evidence)
	// A diagnostic from a pre-catalog snapshot can gain its missing clock
	// after backfill. It still lacks the parent IDs required for execution.
	if before["unused_since"] == nil && before["drop_index_oid"] != nil &&
		after["table_oid"] == nil && after["database_oid"] == nil {
		delete(after, "unused_since")
	}
	a, err := json.Marshal(before)
	if err != nil {
		return false
	}
	b, err := json.Marshal(after)
	return err == nil && bytes.Equal(a, b)
}

// A later publication can arrive between persisting the finding and writing
// the recommendation. Lock the matching episode until the proposal commits.
// An operation already in progress stays with the row it originally claimed.
func guardIndexObservation(
	ctx context.Context, tx pgx.Tx, p Proposal, previous Recommendation, source string,
) (ProposeResult, error) {
	if previous.ID != 0 && !previous.State.Terminal() && !CanRevise(previous.State) {
		return ProposeResult{Recommendation: previous, Outcome: OutcomeHeld}, nil
	}
	var id int64
	var detail []byte
	var forward, inverse string
	err := tx.QueryRow(ctx, `/* pg_sage */ SELECT id, detail,
		COALESCE(recommended_sql,''), COALESCE(rollback_sql,'')
		FROM sage.findings WHERE category=$1 AND object_identifier=$2
		AND status='open' FOR SHARE`, p.Category, strings.TrimSpace(p.Target)).
		Scan(&id, &detail, &forward, &inverse)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return ProposeResult{}, fmt.Errorf("read index observation: %w", err)
	}
	if err != nil || !SameIndexObservation(detail, p.Evidence) ||
		!SameApprovedSQL(forward, inverse, p.ForwardSQL, p.InverseSQL) {
		return ProposeResult{Outcome: OutcomeNoFinding}, nil
	}
	if previous.ID == 0 || previous.State.Terminal() ||
		previous.FindingID != nil && *previous.FindingID == id {
		return ProposeResult{}, nil
	}
	// A new finding needs a new decision even when every byte of SQL and
	// evidence is identical. An old (recommendation ID, hash) must stay dead.
	if err := retireIndexDecision(ctx, tx, previous); err != nil {
		return ProposeResult{}, err
	}
	return createHead(ctx, tx, p, source)
}

func retireIndexDecision(ctx context.Context, tx pgx.Tx, rec Recommendation) error {
	const reason = "The original index observation ended. Review the new finding."
	m := move{id: rec.ID, from: rec.State, to: StateSuperseded, revision: rec.Revision,
		actor: ActorAnalyzer, reason: reason}
	if err := applyMove(ctx, tx, m, `, reason=$6, next_attempt_at=NULL`, reason); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
		SET status='superseded', reason=$2
		WHERE recommendation_id=$1 AND status IN ('pending','approved','failed')
		  AND worker='' AND action_log_id IS NULL AND reverts_action_id IS NULL`, rec.ID, reason)
	if err != nil {
		return fmt.Errorf("retire queued index recommendation %d: %w", rec.ID, err)
	}
	return nil
}
