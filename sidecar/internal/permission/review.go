package permission

import (
	"context"
	"fmt"
	"time"
)

// ReviewKinds covers the three kinds that can earn unattended execution.
// Keep individual kinds independent even when older receipts use short names.
type ReviewKinds struct {
	Upkeep bool `json:"upkeep"`
	Table  bool `json:"table_settings"`
	Index  bool `json:"index_add"`
}

func (r Record) RequiresReview(kind Kind) bool {
	switch kind {
	case IndexAdd:
		return r.Review.Index
	case TableSettings:
		return r.Review.Table
	case Upkeep:
		return r.Review.Upkeep
	default:
		return false
	}
}

// Only a successful undo counts. Read bounded results from the target, never
// from a shared metadata database. A fresh operator choice restarts the clock.
const recentUndos = `/* pg_sage permission */ WITH history AS (
 SELECT CASE
  WHEN action_type IN ('create_index','reindex','create_index_concurrently',
     'reindex_concurrently') THEN 'index_add'
  WHEN action_type IN ('create_statistics','set_column_statistics','set_table_autovacuum')
    OR (action_type='alter' AND sql_executed ~* 'ALTER[[:space:]]+TABLE') THEN 'table_settings'
  WHEN action_type IN ('analyze','vacuum','analyze_table','vacuum_table') THEN 'upkeep'
 END AS kind, coalesce(measured_at, executed_at) AS undone
 FROM sage.action_log WHERE outcome IN ('rolled_back','reverted'))
 SELECT kind, min(undone), max(undone), now()
 FROM history WHERE kind IS NOT NULL AND undone>$1
 AND undone>now()-interval '720 hours' AND undone<=now()
 GROUP BY kind HAVING count(*) >= 2`

func (s *Store) reviewUndos(ctx context.Context, r *Record) error {
	rows, err := s.target.Query(ctx, recentUndos, r.UpdatedAt)
	if err != nil {
		return fmt.Errorf("read previous undos: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k Kind
		var first, last, now time.Time
		if err = rows.Scan(&k, &first, &last, &now); err != nil {
			return fmt.Errorf("read undo history: %w", err)
		}
		if !SteppedBack([]time.Time{first, last}, now) {
			continue
		}
		switch k {
		case IndexAdd:
			r.Review.Index = true
		case TableSettings:
			r.Review.Table = true
		case Upkeep:
			r.Review.Upkeep = true
		}
	}
	return rows.Err()
}
