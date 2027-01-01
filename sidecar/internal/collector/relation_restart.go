package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/snapstore"
)

// The startup comparison is optional. Beyond these bounds start a fresh
// period rather than bringing a large catalog into the collector twice.
const (
	restartBytes = 32 << 20
	restartItems = 65536
)

// Require four documents at exactly the marker's timestamp. A fifth row,
// or a newer partial publication without a system marker, is ambiguous.
// A surviving query sample can be the only evidence of a later cycle
// whose whole snapshot write failed. Check the same registered store.
// Check the full row or delta's item count before expanding it. Limit the
// combined expanded text sent to Go, including any keyframe contents.
var priorRelationsSQL = `/* pg_sage collector */
WITH latest AS MATERIALIZED (
    SELECT s.category, s.collected_at, s.base_id, s.data
      FROM sage.snapshots s
     WHERE {db:s} AND s.collected_at >= $1
       AND s.category IN ('system','tables','indexes','partitions')
       AND NOT EXISTS (SELECT 1 FROM sage.query_store q
                        WHERE {db:q} AND q.captured_at > $1)
     LIMIT 5
), docs AS MATERIALIZED (
    SELECT s.category, CASE WHEN s.collected_at = $1 AND pg_column_size(s.data) <= $2::int
           AND CASE WHEN s.base_id IS NOT NULL THEN (s.data->>'n')::int
                    WHEN jsonb_typeof(s.data) = 'array' THEN jsonb_array_length(s.data)
                    ELSE 0 END BETWEEN 0 AND $3
           THEN ` + snapstore.DataSQL("s") + ` END AS doc
      FROM latest s
)
SELECT category, CASE WHEN sum(octet_length(doc::text)) OVER () <= $2::int
       AND CASE WHEN jsonb_typeof(doc) = 'array' THEN jsonb_array_length(doc) <= $3
                ELSE true END THEN doc END
  FROM docs`

func priorRelations(ctx context.Context, store histstore.Store, mark *relationContinuity,
	at time.Time) (*Snapshot, error) {
	rows, err := store.Query(ctx, priorRelationsSQL, mark.At, restartBytes, restartItems)
	if err != nil {
		return nil, fmt.Errorf("read last observation: %w", err)
	}
	defer rows.Close()
	s := &Snapshot{CollectedAt: mark.At}
	targets := map[string]any{"system": &s.System, "tables": &s.Tables,
		"indexes": &s.Indexes, "partitions": &s.Partitions}
	for rows.Next() {
		var category string
		var raw []byte
		if err := rows.Scan(&category, &raw); err != nil {
			return nil, fmt.Errorf("read last catalog row: %w", err)
		}
		if targets[category] == nil || len(raw) == 0 {
			return nil, fmt.Errorf("ambiguous, unreadable or oversized %s observation", category)
		}
		if err := json.Unmarshal(raw, targets[category]); err != nil {
			return nil, fmt.Errorf("decode previous %s observation: %w", category, err)
		}
		delete(targets, category)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read previous catalog: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("restore previous catalog: %w", err)
	}
	finish := s.System.WALReadAt
	if len(targets) != 0 || finish.Before(mark.At) || !finish.Before(at) ||
		s.System.RelationContinuity == nil || !s.System.RelationContinuity.At.Equal(mark.At) ||
		!s.observeCounters(nil, mark) {
		return nil, errors.New("incomplete or inconsistent previous observation")
	}
	s.System.RelationContinuity = mark
	return s, nil
}
