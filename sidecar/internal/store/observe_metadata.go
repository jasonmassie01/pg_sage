package store

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

// ObserveMember is one control-database snapshot. It deliberately cannot
// carry a connection string, diagnostic, proposal text, or a raw grade.
type ObserveMember struct {
	ID                                    int64
	Name, DBName, Tier                    string
	Enabled, IdentityOK                   bool
	Owner, Source, SetName, Creator       string
	DiscoveryID                           int64
	DiscoveryStatus                       string
	RegisteredAt                          time.Time
	EnrolledAt, FirstGradedAt, BaselineAt *time.Time
	AdoptedAt, ExpiresAt                  *time.Time
	CensusTTL                             bool
	SweptAt                               *time.Time
	SweepStatus                           string
	Count, Complete, Total                *int
	LastAt                                *time.Time
	LastCount                             *int
	UnverifiedVisit                       bool
}

// Include both registration and endpoint. Neither a name nor a mutable row's
// ID alone guarantees the result belongs to the endpoint registered today.
const observeStamp = `encode(sha256(convert_to(
	jsonb_build_array(m.id,m.host,m.port,m.database_name)::text, 'UTF8')), 'hex')`

// Keep the join bounded even if multiple discovery rows point to a member.
// Never use a name-only census proposal after a replacement or an extension.
// Project bounded integers explicitly. Text, negative, null and malformed
// values must remain absent rather than becoming a clean zero.
const observeMembersSQL = `/* pg_sage */
WITH latest AS (
	SELECT id, run_at FROM sage.sprawl_census_runs
	WHERE finished_at IS NOT NULL ORDER BY period DESC LIMIT 1
), members AS (
	SELECT m.id, m.name, m.database_name, m.host, m.port, m.tier, m.enabled,
		m.owner, m.discovered_source, m.created_at, m.updated_at, m.adopted_at,
		m.expires_at, ` + observeStamp + ` AS stamp
	FROM sage.databases m WHERE ($1::int = 0 OR m.id = $1)
	ORDER BY m.enabled DESC NULLS LAST, (m.tier='observe_only') DESC, m.id
	LIMIT $2
)
SELECT m.id, left(m.name,257), left(m.database_name,257), m.tier, COALESCE(m.enabled,false),
	left(COALESCE(m.owner,''),257), left(COALESCE(m.discovered_source,''),257),
	left(COALESCE(d.set_name,''),257), left(COALESCE(d.creator,''),257),
	COALESCE(d.id,0), COALESCE(d.status,''), m.created_at, d.enrolled_at, d.first_graded_at,
	d.baseline_at, m.adopted_at, m.expires_at,
	COALESCE(m.enabled AND m.adopted_at IS NULL AND d.status='enrolled'
		AND c.proposal IS NOT NULL AND c.proposal <> ''
		AND m.created_at <= c.run_at AND m.updated_at <= c.run_at
		AND (d.enrolled_at IS NULL OR d.enrolled_at <= c.run_at),false),
	COALESCE(
		((m.discovered_source IS NULL AND d.id IS NULL) OR
		 (d.refs=1 AND m.discovered_source=d.source AND m.host=d.host AND m.port=d.port
		  AND m.database_name=d.dbname AND (d.status='adopted')=(m.adopted_at IS NOT NULL)))
		AND (m.tier <> 'observe_only' OR w.database_id IS NULL OR
		 CASE WHEN w.grade ? '_target' THEN w.grade->>'_target'=m.stamp
		      ELSE d.id IS NOT NULL OR m.updated_at <= w.swept_at END),false),
	w.database_id IS NOT NULL AND NOT (w.grade ? '_target')
	  AND (m.updated_at IS NULL OR m.updated_at > w.swept_at),
	w.swept_at, COALESCE(w.status,''),
	CASE WHEN w.status='ok' AND jsonb_typeof(w.grade->'exposure_findings')='number'
	     AND w.grade->>'exposure_findings' ~ '^[0-9]{1,9}$'
	     THEN (w.grade->>'exposure_findings')::int END,
	CASE WHEN w.status='ok' AND jsonb_typeof(w.grade->'exposure_complete')='number'
	     AND w.grade->>'exposure_complete' ~ '^[0-9]{1,9}$'
	     THEN (w.grade->>'exposure_complete')::int END,
	CASE WHEN w.status='ok' AND jsonb_typeof(w.grade->'exposure_total')='number'
	     AND w.grade->>'exposure_total' ~ '^[0-9]{1,9}$'
	     THEN (w.grade->>'exposure_total')::int END,
	CASE WHEN w.grade#>>'{_previous,target}'=m.stamp
	     AND jsonb_typeof(w.grade#>'{_previous,count}')='number'
	     AND w.grade#>>'{_previous,count}' ~ '^[0-9]{1,9}$'
	     THEN (w.grade#>>'{_previous,count}')::int END,
	left(COALESCE(w.grade#>>'{_previous,at}',''),48)
FROM members m
LEFT JOIN sage.observe_sweeps w ON w.database_id=m.id
LEFT JOIN LATERAL (
	SELECT source,host,port,dbname,id,status,set_name,creator,enrolled_at,
	       first_graded_at,baseline_at,count(*) OVER () AS refs
	FROM sage.discovered_databases
	WHERE database_id=m.id AND status IN ('enrolled','adopted') ORDER BY id DESC LIMIT 1
) d ON true
LEFT JOIN latest l ON true
LEFT JOIN sage.sprawl_census c ON c.run_id=l.id AND c.database_key=m.name
	AND c.kind='observe_only' AND c.status='measured' AND c.run_at=l.run_at
	AND c.run_at <= $3
ORDER BY m.enabled DESC NULLS LAST, (m.tier='observe_only') DESC, m.id`

// ObserveMembers performs a single read at a single statement snapshot.
// Zero selects the fleet plus one overflow sentinel. IDs are SERIAL in the
// registration table, BIGSERIAL in the independent discovery table.
func (s *DiscoveryStore) ObserveMembers(ctx context.Context, id int64, at time.Time) (
	[]ObserveMember, error) {
	if s == nil || s.pool == nil {
		return nil, fmt.Errorf("observe-only fleet metadata is unavailable")
	}
	if id < 0 || id > math.MaxInt32 || at.IsZero() {
		return nil, fmt.Errorf("%w: invalid observe-only registration or time", ErrValidation)
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(qctx, observeMembersSQL, id,
		MaxObserveOnlyMembers+MaxFullMembers+1, at)
	if err != nil {
		return nil, fmt.Errorf("reading observe-only registrations: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanObserveMember)
	if err != nil {
		return nil, fmt.Errorf("scanning observe-only registrations: %w", err)
	}
	return out, nil
}

func scanObserveMember(row pgx.CollectableRow) (ObserveMember, error) {
	var m ObserveMember
	var last string
	var created *time.Time
	err := row.Scan(&m.ID, &m.Name, &m.DBName, &m.Tier, &m.Enabled, &m.Owner, &m.Source,
		&m.SetName, &m.Creator, &m.DiscoveryID, &m.DiscoveryStatus, &created, &m.EnrolledAt,
		&m.FirstGradedAt, &m.BaselineAt, &m.AdoptedAt, &m.ExpiresAt, &m.CensusTTL,
		&m.IdentityOK, &m.UnverifiedVisit, &m.SweptAt, &m.SweepStatus, &m.Count,
		&m.Complete, &m.Total,
		&m.LastCount, &last)
	if err != nil {
		return ObserveMember{}, err
	}
	if created != nil {
		m.RegisteredAt = *created
	}
	if ts, err := time.Parse(time.RFC3339Nano, last); err == nil && m.LastCount != nil {
		m.LastAt = &ts
	} else {
		m.LastCount = nil
	}
	return m, nil
}
