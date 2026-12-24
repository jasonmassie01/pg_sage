package experiment

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/catalogread"
)

// Only ordinary native heaps and built-in integers are supported. Relation
// names are parameters here and quoted identifiers in the fixed probes.
// Neither application rows nor pg_stats values are read on the live source.
const stateSQL = `/* pg_sage column_statistics_v1 */
 SELECT (SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database()),
        c.oid,c.relfilenode,a.attnum,a.atttypid,coalesce(a.attstattarget,-1)::int,
        d.setting::int,d.source,current_setting('server_version_num')::int/10000,
        c.reltuples::float8,pg_relation_size(c.oid)
   FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON c.relnamespace=n.oid
   JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid
   JOIN pg_catalog.pg_am am ON am.oid=c.relam AND am.amname='heap'
   JOIN pg_catalog.pg_settings d ON d.name='default_statistics_target'
  WHERE n.nspname=$1 AND c.relname=$2 AND a.attname=$3
    AND a.attnum>0 AND NOT a.attisdropped AND a.attgenerated=''
    AND a.atttypid IN (20,21,23)
    AND c.relkind='r' AND c.relpersistence='p' AND NOT c.relispartition
    AND NOT c.relrowsecurity AND NOT c.relhasrules
    AND pg_has_role(c.relowner,'USAGE') AND has_table_privilege(c.oid,'SELECT')
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_inherits
                    WHERE inhparent=c.oid OR inhrelid=c.oid)
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_event_trigger WHERE evtenabled<>'D')
    AND EXISTS (SELECT FROM pg_catalog.pg_stats s WHERE s.schemaname=n.nspname
                AND s.tablename=c.relname AND s.attname=a.attname AND NOT s.inherited)`

func readState(ctx context.Context, db catalogread.Querier, q Request) (*State, error) {
	var s State
	err := db.QueryRow(ctx, stateSQL, q.Schema, q.Table, q.Column).Scan(
		&s.DatabaseOID, &s.RelationOID, &s.FileNode, &s.Attribute,
		&s.TypeOID, &s.Target, &s.Default,
		&s.DefaultSource, &s.Major, &s.Rows, &s.Bytes)
	if err != nil {
		return nil, err
	}
	s.Inherited = s.Target == -1
	return &s, nil
}

func source(ctx context.Context, pool *pgxpool.Pool, q Request) (s *State, err error) {
	limit := catalogread.Timeouts{Statement: 2 * time.Second, Lock: 500 * time.Millisecond}
	tx, err := catalogread.Begin(ctx, pool, limit)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cleanupErr := rollback(tx); cleanupErr != nil && err == nil {
			s, err = nil, cleanupErr
		}
	}()
	if _, err := tx.Exec(ctx, `SET LOCAL search_path=pg_catalog,pg_temp`); err != nil {
		return nil, err
	}
	return readState(ctx, tx, q)
}

func rollback(tx pgx.Tx) error {
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return tx.Rollback(cleanup)
}

func (s State) effective() int {
	if s.Inherited {
		return s.Default
	}
	return s.Target
}

func (s State) bounded() bool {
	return s.Rows >= 100 && s.Rows <= 2_000_000 && s.Bytes > 0 && s.Bytes <= maxHeapBytes &&
		s.RelationOID > 0 && s.FileNode > 0 && s.effective() > 0
}

// A logical clone can have different OIDs. Pin both incarnations separately
// and allow at most a 5% difference in catalog cardinality and heap bytes.
func fidelityReason(a, b *State) string {
	switch {
	case !a.bounded() || !b.bounded():
		return fmt.Sprintf("clone fidelity outside bounds: %.0f rows and %d bytes", b.Rows, b.Bytes)
	case a.Major != b.Major:
		return "clone fidelity mismatch in PostgreSQL version"
	case a.TypeOID != b.TypeOID || a.Attribute != b.Attribute ||
		a.Target != b.Target || a.Default != b.Default:
		return "clone fidelity mismatch in column metadata or prior statistics target"
	case !sizeWithin(a, b):
		return fmt.Sprintf("clone fidelity differs by over 5%%: %.0f vs %.0f rows, %d vs %d bytes",
			a.Rows, b.Rows, a.Bytes, b.Bytes)
	}
	return ""
}

// sizeWithin reports whether b's catalog cardinality and heap bytes are
// within 5% of a's.
func sizeWithin(a, b *State) bool {
	return math.Abs(a.Rows-b.Rows) <= a.Rows*0.05 &&
		math.Abs(float64(a.Bytes-b.Bytes)) <= float64(a.Bytes)*0.05
}
