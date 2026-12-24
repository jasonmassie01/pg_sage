package evidence

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/optimizer"
	"github.com/pg-sage/sidecar/internal/sanitize"
)

// Only the newest matching optimizer recommendation is considered. Avoid
// loading raw query text, model rationale, arbitrary detail or object data.
// Optimizer IDs describe a table workload. Require one numeric ID in both
// records before attributing an index to this query. The text comparison
// also rejects fractional representations that compare equal as JSON numbers.
const pilotFindings = `/* pg_sage review_catalog_v1 */
 WITH active AS (
  SELECT id,category,object_identifier,object_type,last_seen,detail,recommended_sql,rollback_sql
  FROM sage.findings WHERE EXISTS(SELECT 1 FROM sage.review_investigation
     WHERE database_name=$1 AND run_id=$4 AND state IN ('investigating','concluded'))
   AND status='open'
   AND last_seen BETWEEN $3 AND now() AND resolved_at IS NULL AND acted_on_at IS NULL
   AND (suppressed_until IS NULL OR suppressed_until<=now())
   AND category IN ('query_regression','missing_index')
 )
 SELECT current_database(),(SELECT oid FROM pg_catalog.pg_database
  WHERE datname=current_database()), r.id::text,coalesce(i.id::text,''),
  coalesce(i.detail->>'table',''),
  coalesce(i.recommended_sql,''),coalesce(i.rollback_sql,''),coalesce(i.object_identifier,''),
  CASE WHEN octet_length(study.doc::text)<=512 THEN study.doc END
 FROM active r LEFT JOIN LATERAL (
  SELECT * FROM active WHERE category='missing_index' AND object_type='index'
   AND detail->'queryids'=jsonb_build_array(r.detail->'queryid')
   AND detail #>> '{queryids,0}'=$2
   AND detail->>'ddl'=recommended_sql AND detail->>'drop_ddl'=rollback_sql
   AND octet_length(recommended_sql)<=4096 AND octet_length(rollback_sql)<=512
   AND octet_length(object_identifier)<=4096 AND octet_length(detail->>'table')<=128
  ORDER BY last_seen DESC,id DESC LIMIT 1
 ) i ON true` + plannerStudy + `
 WHERE r.category='query_regression' AND r.object_type='query'
  AND jsonb_typeof(r.detail->'queryid')='number'
  AND r.object_identifier='queryid:'||$2 AND r.detail->>'queryid'=$2
  ORDER BY r.last_seen DESC,r.id DESC LIMIT 1`

type indexCandidate struct {
	id, table, ddl, drop, identity string
	study                          []byte
}

// ErrTargetBusy distinguishes transient contention from changed evidence.
// Never return a new proposal under contention. Only a recheck reconstructs
// the target for comparison, and that result still carries this refusal.
var ErrTargetBusy = errors.New("conflicting table locks")

// Use the same wording as historical, revision-bound decisions.
const lockBlocked = "Wait for conflicting table locks to clear, then recheck the target."

// BlockedByLock reports a live preflight refusal, never a model opinion.
func (p Pilot) BlockedByLock() bool {
	return p.Status == "observe" && p.Decision == lockBlocked
}

func inspect(ctx context.Context, tx pgx.Tx, p *Pilot, recheck bool, out *Planner) error {
	var r string
	var c indexCandidate
	err := tx.QueryRow(ctx, pilotFindings, p.Database, p.QueryID, p.From, p.RunID).
		Scan(&p.PhysicalDatabase, &p.DatabaseOID, &r, &c.id, &c.table, &c.ddl, &c.drop,
			&c.identity, &c.study)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	p.EvidenceIDs = append(p.EvidenceIDs, "finding/"+r)
	p.Decision = "Inspect query plans. No supported index was verified for this query alone."
	if c.id == "" {
		return nil
	}
	p.EvidenceIDs = append(p.EvidenceIDs, "finding/"+c.id)
	spec, ok := c.supported()
	if !ok {
		return nil
	}
	planner := readPlanner(c.study)
	if planner == nil {
		p.Decision = plannerRefusal
		return nil
	}
	target, err := liveTarget(ctx, tx, spec)
	if err != nil {
		return err
	}
	switch {
	case target.contended() && !recheck:
		p.Decision = lockBlocked
		p.Conflict = &LockedIndex{Target: c.table, TableOID: target.oid, FindingID: c.id,
			Keys: target.keys, Name: spec.Name, Held: target.held, Queued: target.queued}
	case target.oid != 0 && len(target.keys) > 0:
		p.recommend(c, target)
		*out = *planner
		if target.contended() {
			return ErrTargetBusy
		}
	}
	return nil
}

// Limit this preview to ordinary one-to-four-column B-tree keys. This
// grammar also excludes conditional creation, functions and predicates.
const simpleName = `(?:"[a-z_][a-z0-9_]{0,62}"|[a-z_][a-z0-9_]{0,62})`

var simpleIndex = regexp.MustCompile(`(?i)^CREATE\s+INDEX\s+CONCURRENTLY\s+` + simpleName +
	`\s+ON\s+` + simpleName + `\.` + simpleName + `\s*(?:USING\s+btree\s*)?\(\s*` +
	simpleName + `(?:\s*,\s*` + simpleName + `){0,3}\s*\);?$`)

func (c indexCandidate) supported() (optimizer.IndexSpec, bool) {
	s, err := optimizer.ParseIndexDDL(c.ddl)
	if err != nil || !simpleIndex.MatchString(c.ddl) ||
		executor.ValidateExecutorSQL(c.ddl) != nil ||
		c.table != s.TableSchema+"."+s.TableName || c.identity != c.table+"|"+s.Fingerprint() ||
		strings.HasPrefix(s.TableSchema, "pg_") || s.TableSchema == "information_schema" ||
		s.TableSchema == "sage" {
		return s, false
	}
	drop := "DROP INDEX CONCURRENTLY IF EXISTS " +
		sanitize.QuoteQualifiedName(s.TableSchema, s.Name)
	return s, c.drop == drop
}

type indexTarget struct {
	oid          uint32
	keys         []KeyAttribute
	held, queued int
}

func (t indexTarget) contended() bool { return t.held > 0 || t.queued > 0 }

// Treat both held and queued conflicts with concurrent index creation as
// a reason to wait. Match the database as well as the relation OID.
// This read makes no reservation. A later action requires its own check.
const targetCatalog = `/* pg_sage review_catalog_v1 */
 SELECT t.oid,k.attrs,locks.held,locks.queued
 FROM pg_catalog.pg_class t
 JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
 CROSS JOIN LATERAL (
  SELECT count(*) FILTER(WHERE l.granted) held,
   count(*) FILTER(WHERE NOT l.granted) queued
  FROM pg_catalog.pg_locks l
  WHERE l.locktype='relation' AND l.relation=t.oid AND
    l.database=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
    AND l.pid IS DISTINCT FROM pg_backend_pid()
    AND l.mode IN ('ShareUpdateExclusiveLock','ShareLock','ShareRowExclusiveLock',
      'ExclusiveLock','AccessExclusiveLock')
 ) locks
 CROSS JOIN LATERAL (
  SELECT jsonb_agg(jsonb_build_object('name',a.attname,'attnum',a.attnum,
    'type_oid',a.atttypid::bigint,'type_mod',a.atttypmod,
    'collation_oid',a.attcollation::bigint,'not_null',a.attnotnull) ORDER BY key_pos) attrs
  FROM unnest($4::text[]) WITH ORDINALITY AS names(col,key_pos)
  JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attname=names.col
  WHERE a.attnum>0 AND NOT a.attisdropped
  HAVING count(DISTINCT a.attnum)=cardinality($4::text[])
 ) k
 WHERE n.nspname=$1 AND t.relname=$2 AND t.relkind='r' AND t.relpersistence='p'
 AND NOT EXISTS(SELECT FROM pg_catalog.pg_class i WHERE i.relnamespace=n.oid AND i.relname=$3)
 AND NOT EXISTS(
   SELECT FROM pg_catalog.pg_index ix
   WHERE ix.indrelid=t.oid AND ix.indnkeyatts>=cardinality($4::text[])
   AND NOT EXISTS (
    SELECT FROM unnest($4::text[]) WITH ORDINALITY AS proposed(col,pos)
    WHERE (k.attrs->(pos::int-1)->>'attnum')::int<>ix.indkey[pos::int-1]))`

func liveTarget(ctx context.Context, tx pgx.Tx, s optimizer.IndexSpec) (indexTarget, error) {
	columns := strings.Split(s.Keys, ",")
	for i, k := range columns {
		columns[i] = strings.Trim(strings.TrimSpace(k), `"`)
	}
	var target indexTarget
	err := tx.QueryRow(ctx, targetCatalog, s.TableSchema, s.TableName, s.Name, columns).
		Scan(&target.oid, &target.keys, &target.held, &target.queued)
	if errors.Is(err, pgx.ErrNoRows) {
		return indexTarget{}, nil
	}
	return target, err
}
