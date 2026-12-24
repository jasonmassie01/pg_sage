package workpack

import (
	"context"
	"time"

	"github.com/pg-sage/sidecar/internal/snapstore"
)

// IndexHistory describes observed endpoints, independently of Pack.Window.
// Snapshot envelopes can be checked for gaps without expanding every index array.
type IndexHistory struct {
	OID           uint32    `json:"indexrelid"`
	First         time.Time `json:"first"`
	Last          time.Time `json:"last"`
	Epoch         string    `json:"epoch"`
	MaxGapSeconds int64     `json:"max_gap_seconds"`
}

// Covers allows one hour of edge jitter for half-open hourly windows.
// The two observation streams must both have at least daily readings.
func (h *IndexHistory) Covers(days int) bool {
	return h != nil && h.OID != 0 && h.Epoch != "" && !h.First.IsZero() &&
		days >= 14 && days <= 100 && h.MaxGapSeconds > 0 && h.MaxGapSeconds <= 86400 &&
		h.Last.Sub(h.First) >= time.Duration(days)*24*time.Hour-time.Hour
}

var indexCoverageSQL = `/* pg_sage */
WITH samples AS (
 SELECT s.category,s.collected_at AS t,
 CASE WHEN s.category='system'
 THEN ` + snapstore.DataSQL("s") + `->>'relation_stats_epoch' END epoch
 FROM sage.snapshots s WHERE {db:s} AND s.category IN ('system','indexes')
 AND s.collected_at BETWEEN $1 AND $2 AND ` + snapstore.NonEmptySQL("s") + `
), gaps AS (
 SELECT *,t-lag(t,1,$1) OVER(PARTITION BY category ORDER BY t) AS gap FROM samples
), spans AS (
 SELECT max(epoch) epoch,greatest(max(gap),$2-max(t)) AS gap,count(*) n
 FROM gaps GROUP BY category
)
SELECT COALESCE(max(epoch),''),CASE WHEN count(*)=2 AND min(n)>=2
 THEN ceil(extract(epoch FROM max(gap)))::bigint ELSE 0 END FROM spans`

func (r reader) indexCoverage(ctx context.Context, h *IndexHistory) error {
	err := r.st.QueryRow(ctx, indexCoverageSQL, h.First, h.Last).Scan(&h.Epoch, &h.MaxGapSeconds)
	if err != nil {
		return r.fail("index coverage", err)
	}
	return nil
}

// TableHistory bounds a maintenance counter delta. It does not certify
// continuous monitoring, or qualify a table for any action.
type TableHistory struct {
	OID   uint32    `json:"relid"`
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}
