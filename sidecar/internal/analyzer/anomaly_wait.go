package analyzer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/baseline"
)

// A normal streak is evidence against one particular open row, never against
// a later peer observation. Compare xmin only for equality, never for order.
type waitRow struct {
	id, version       string
	episode, observed time.Time
}

// Reconcile the bounded wait set on every cycle. Do not publish a partial read.
func (a *Analyzer) loadWaitEpisodes(ctx context.Context) error {
	if a.pool == nil {
		return nil
	}
	ids := make([]string, 0, len(waitClasses))
	for _, class := range waitClasses {
		ids = append(ids, MetricWaitSessions+":"+class)
	}
	rows, err := a.catalog().Query(ctx, `/* pg_sage analyzer */
	    SELECT object_identifier,id::text,xmin::text,
	           COALESCE(detail->>'episode_start',''),created_at,
	           COALESCE(detail->>'wait_observed_at',''),last_seen
	    FROM sage.findings WHERE category=$1 AND status='open'
	    AND object_identifier=ANY($2::text[])`, CategoryWorkloadAnomaly, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	open := make(map[string]waitRow)
	for rows.Next() {
		var ident, start, stamp string
		var r waitRow
		if err := rows.Scan(&ident, &r.id, &r.version, &start, &r.episode,
			&stamp, &r.observed); err != nil {
			return err
		}
		if at, err := time.Parse(time.RFC3339Nano, start); err == nil {
			r.episode = at
		}
		// Old rows have no collection timestamp. Require evidence newer than
		// the last write in that case, not merely newer than the episode start.
		if at, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
			r.observed = at
		}
		open[ident] = r
	}
	if err := rows.Err(); err != nil {
		return err
	}
	a.restoreWaitRows(open)
	return nil
}

func (a *Analyzer) restoreWaitRows(open map[string]waitRow) {
	for ident := range a.waitRows {
		if _, ok := open[ident]; !ok {
			delete(a.anomalies, ident)
		}
	}
	for ident, r := range open {
		if st := a.anomalies[ident]; st != nil && st.open && a.waitRows[ident] == r {
			continue
		}
		a.anomalies[ident] = &anomalyState{open: true, episode: r.episode}
	}
	a.waitRows = open
}

// A late snapshot can predate a peer's hot reading. Treat it as an unobserved
// sample for that class, including when teaching the baseline.
func (a *Analyzer) freshWaitSamples(samples []baseline.Sample, at time.Time) []baseline.Sample {
	if len(a.waitRows) == 0 {
		return samples
	}
	return slices.DeleteFunc(samples, func(s baseline.Sample) bool {
		if s.Key.Metric != MetricWaitSessions {
			return false
		}
		r, ok := a.waitRows[MetricWaitSessions+":"+s.Key.Key]
		return ok && !at.After(r.observed)
	})
}

// Workload waits are resolved only on the row observed while scoring. Shield
// even unknown rows from the generic pass in case a peer has just opened one.
func (a *Analyzer) resolveCategory(ctx context.Context, cat string,
	active map[string]bool) ([]ClearedFinding, error) {
	var waits []ClearedFinding
	var waitErr error
	if cat == CategoryWorkloadAnomaly && a.waitRows != nil {
		waits, waitErr = a.resolveWaitRows(ctx, active)
	}
	other, err := resolveClearedFindings(ctx, a.pool, active, cat, a.eval.observedIdentities(cat))
	return append(other, waits...), errors.Join(err, waitErr)
}

func (a *Analyzer) resolveWaitRows(ctx context.Context, active map[string]bool) (
	[]ClearedFinding, error) {
	var closed []ClearedFinding
	var errs []error
	for _, class := range waitClasses {
		ident := MetricWaitSessions + ":" + class
		if active[ident] {
			continue
		}
		active[ident] = true
		r, seen := a.waitRows[ident]
		// Only the second consecutive normal verdict drops an open series.
		if !seen || a.anomalies[ident] != nil {
			continue
		}
		var c ClearedFinding
		err := a.pool.QueryRow(ctx, `/* pg_sage analyzer */ UPDATE sage.findings
		    SET status='resolved',resolved_at=now()
		    WHERE id=$1 AND object_identifier=$2 AND category=$3 AND status='open'
		      AND xmin::text=$4
		    RETURNING category,object_identifier,severity,title`,
			r.id, ident, CategoryWorkloadAnomaly, r.version).
			Scan(&c.Category, &c.ObjectIdentifier, &c.Severity, &c.Title)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // now a different version, already closed, or suppressed
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("resolve wait anomaly %s: %w", ident, err))
			continue
		}
		closed = append(closed, c)
	}
	return closed, errors.Join(errs...)
}
