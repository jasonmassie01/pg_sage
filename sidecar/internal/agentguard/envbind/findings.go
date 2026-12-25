package envbind

import (
	"context"
	"encoding/json"
	"fmt"
)

// FindingCategory is the critical finding of a binding that no longer
// holds (G1-04b): a re-pointed DSN, a physical database under two labels,
// a branch without its receipt.
const FindingCategory = "agent_environment_binding"

const raiseFindingSQL = `/* pg_sage agent_env_finding v1 */
INSERT INTO sage.findings AS f (category, severity, object_type, object_identifier, title,
    detail, recommendation, recommended_sql, rollback_sql, status, last_seen,
    occurrence_count)
VALUES ($1, 'critical', 'database', $2, $3, $4, $5, '', '', 'open', now(), 1)
ON CONFLICT (category, object_identifier) WHERE status = 'open' DO UPDATE SET
    title = EXCLUDED.title, detail = EXCLUDED.detail,
    recommendation = EXCLUDED.recommendation, last_seen = now(),
    occurrence_count = f.occurrence_count + 1
WHERE f.detail IS DISTINCT FROM EXCLUDED.detail OR f.title IS DISTINCT FROM EXCLUDED.title
   OR f.recommendation IS DISTINCT FROM EXCLUDED.recommendation
   OR f.last_seen < now() - interval '1 hour'`

// A previous label conflict needs a fresh physical-key comparison. An
// automatic prod row can only settle a prod-side conflict, never a missing
// branch receipt or the loss of a previously verified label.
const resolveFindingSQL = `/* pg_sage agent_env_finding v1 */
UPDATE sage.findings SET status = 'resolved', resolved_at = now()
WHERE category = $1 AND object_identifier = $2 AND status = 'open'
  AND ($3 OR (detail->>'label' = 'prod' AND detail->'reasons' ? 'two_labels'))
  AND ($4 OR NOT (detail->'reasons' ? 'two_labels'))`

// Findings can reach notifications and agents. Keep the raw identity,
// original tuple and peer registrations in the operator's live view.
type findingDetail struct {
	Label     Env      `json:"label"`
	Effective Env      `json:"effective"`
	Reasons   []string `json:"reasons"`
	Changed   []string `json:"changed,omitempty"`
	Conflicts int      `json:"conflict_count,omitempty"`
}

// raiseFinding opens (or refreshes) the database's critical finding in its
// own sage schema, keyed by database_id.
func raiseFinding(ctx context.Context, db Database, ev Evidence) error {
	detail, err := json.Marshal(findingDetail{Label: ev.Label,
		Effective: ev.Effective, Reasons: ev.Reasons, Changed: ev.Changed,
		Conflicts: len(ev.Conflicts)})
	if err != nil {
		return fmt.Errorf("encode binding finding of %s: %w", db.Name, err)
	}
	g := guidanceFor(ev.Reasons)
	title := g.cause + ". Production rules apply to agents."
	if _, err := db.Pool.Exec(ctx, raiseFindingSQL, FindingCategory, db.ID, title, detail,
		g.action+"."); err != nil {
		return fmt.Errorf("raise binding finding of %s: %w", db.Name, err)
	}
	return nil
}

func resolveFinding(ctx context.Context, db Database, ev Evidence) error {
	// A quiet or unreadable result is insufficient. Require a verified
	// binding or an observed production label on the same strong identity.
	if ev.Strength == StrengthConfigured || ev.Snapshot == nil ||
		len(ev.Snapshot.Diff(ev.Live)) != 0 {
		return nil
	}
	if !ev.Verified && (ev.Label != EnvProd || ev.SetBy == "" || ev.requested != "") {
		return nil
	}
	confirmed := ev.Verified || ev.SetBy != DefaultSetBy
	if _, err := db.Pool.Exec(ctx, resolveFindingSQL, FindingCategory, db.ID,
		confirmed, ev.Live.PhysicalKey() != ""); err != nil {
		return fmt.Errorf("resolve binding finding of %s: %w", db.Name, err)
	}
	return nil
}
