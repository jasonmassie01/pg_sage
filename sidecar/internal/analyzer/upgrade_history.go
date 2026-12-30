package analyzer

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/pgversion"
)

type observedDetector interface {
	DetectObserved(context.Context) ([]Finding, map[string][]string, error)
}

// The source must come from the same call as the inventory. A concurrent
// timer check must not replace it or turn a skipped day into a successful read.
func (a *Analyzer) detectObserved(ctx context.Context, d observedDetector) (
	[]Finding, map[string][]string, error) {
	upgrade, ok := d.(interface {
		DetectUpgrade(context.Context) ([]Finding, map[string][]string, int, error)
	})
	if !ok {
		return d.DetectObserved(ctx)
	}
	f, observed, major, err := upgrade.DetectUpgrade(ctx)
	switch {
	case err != nil, observed != nil:
		a.deferredSource = 0
	case major > 0:
		a.deferredSource = major
	}
	return f, observed, err
}

// Check the version again in the same statement as the transition. Only exact
// daily monitor keys with matching typed detail can leave the prior scope.
// A peer that already closed or suppressed a row gets the only notification.
const retireSourcesSQL = `/* pg_sage analyzer */
WITH closed AS (
 UPDATE sage.findings f
 SET status='resolved', resolved_at=now(), detail=detail || '{"resolution":"identity_retired"}'
 FROM generate_series(14, $1::int-1) AS src(n),
      generate_series(src.n+1, $2::int) AS dst(n)
 WHERE current_setting('server_version_num')::int / 10000 = $1
   AND f.category='upgrade_readiness' AND f.status='open' AND f.object_type='server'
   AND f.detail @> jsonb_build_object('source_major', src.n, 'target_major', dst.n,
                                     'method', 'pg_upgrade')
   AND (f.detail->>'check' IN ('U1','U2','U3','U4','U5','U6','U7')
        OR (dst.n = 19 AND f.detail->>'check' IN ('pg19_objects', 'cluster_settings')))
   AND f.object_identifier=format('PostgreSQL %s to %s via pg_upgrade: %s',
                                  src.n, dst.n, f.detail->>'check')
 RETURNING f.id, f.created_at, f.category, f.object_identifier, f.severity, f.title
), saved AS (
 INSERT INTO sage.subscription_notice
     (database_name, category, object_identifier, finding_id, finding_created_at,
      title, severity, closing, retired)
 SELECT $3, category, object_identifier, id, created_at, title, severity, true, true
 FROM closed WHERE $4
)
SELECT category, object_identifier, severity, title FROM closed`

func (a *Analyzer) retirePreviousSources(ctx context.Context) error {
	const category = "upgrade_readiness"
	e := a.eval
	newest := pgversion.NewestKnownMajor()
	if e == nil || a.deferredSource <= 14 || a.deferredSource > newest ||
		e.touched(category) || e.held[category] {
		return nil
	}
	limit := a.catalog().Timeouts.Statement
	if limit <= 0 {
		limit = catalogread.Default().Statement
	}
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	queue := a.alertsFindings()
	rows, err := a.pool.Query(bounded, retireSourcesSQL, a.deferredSource, newest,
		a.databaseName, queue)
	if err != nil {
		return fmt.Errorf("retire prior upgrade findings: %w", err)
	}
	closed, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ClearedFinding, error) {
		c := ClearedFinding{Retired: true}
		err := r.Scan(&c.Category, &c.ObjectIdentifier, &c.Severity, &c.Title)
		return c, err
	})
	if err != nil {
		return fmt.Errorf("read retired upgrade findings: %w", err)
	}
	a.deferredSource = 0
	if !queue {
		a.dispatchResolvedCritical(ctx, closed)
	} else if len(closed) > 0 {
		return a.relaySubscriptions(ctx, nil)
	}
	return nil
}
