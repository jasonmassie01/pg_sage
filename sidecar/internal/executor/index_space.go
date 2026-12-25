package executor

import (
	"context"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/optimizer"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/policy"
)

// StorageReader supplies measured free and total bytes. Declared capacity
// alone cannot reveal what else is sharing a volume.
type StorageReader interface {
	FreeStorage(context.Context) (float64, float64, time.Time, error)
}

// SetStorage installs the database's own telemetry before execution starts.
func (e *Executor) SetStorage(reader StorageReader) { e.storage = reader }

func (e *Executor) indexSpace(ctx context.Context, req policy.ActionRequest) *policy.IndexSpace {
	if req.Contract == nil {
		return nil
	}
	var bytes int64
	var source string
	switch req.Contract.ActionType {
	case "create_index_concurrently", policy.ActionRestoreDroppedIndex:
		bytes, source = e.indexBuildBytes(ctx, req.SQL), "catalog"
	case "reindex_concurrently":
		bytes, source = e.indexRebuildBytes(ctx, req.SQL), "existing"
	default:
		return nil
	}
	if bytes < 0 {
		source = "unknown"
	}
	space := &policy.IndexSpace{State: permission.SpaceUnknown, Bytes: bytes, Source: source}
	if e.storage == nil {
		return space
	}
	free, total, at, err := e.storage.FreeStorage(ctx)
	if err != nil {
		return space
	}
	space.State = storageState(bytes, free, total, at, time.Now())
	if space.State != permission.SpaceUnknown {
		space.Free, space.Total, space.SampledAt = free, total, at
	}
	return space
}

func storageState(size int64, free, total float64, at, now time.Time) permission.Space {
	if size < 0 || at.IsZero() || at.After(now) || now.Sub(at) > 15*time.Minute ||
		total <= 0 || free < 0 || free > total || math.IsNaN(free) || math.IsNaN(total) ||
		math.IsInf(total, 0) {
		return permission.SpaceUnknown
	}
	remaining := free - 2*float64(size)
	if remaining < 1<<30 || remaining < total/10 {
		return permission.SpaceShort
	}
	return permission.SpaceEnough
}

func (e *Executor) indexRebuildBytes(ctx context.Context, sql string) int64 {
	name := maintenanceRelation(sql)
	if name == "" || e.pool == nil {
		return -1
	}
	var bytes int64
	err := e.usageRow(ctx, `/* pg_sage executor */
 SELECT pg_catalog.pg_relation_size(c.oid)
 FROM pg_catalog.pg_class c
 WHERE c.oid=pg_catalog.to_regclass($1) AND c.relkind='i'`, name).Scan(&bytes)
	if err != nil {
		return -1
	}
	return bytes
}

var widthColumn = regexp.MustCompile(`^(?:[a-z_][a-z_0-9$]*|"(?:[^"]|"")+")$`)

// Treat partial predicates as full coverage. Estimate data and INCLUDE
// columns alike. Expressions, opclasses and missing statistics are unknown.
func (e *Executor) indexBuildBytes(ctx context.Context, sql string) int64 {
	spec, err := optimizer.ParseIndexDDL(sql)
	if err != nil || e.pool == nil {
		return -1
	}
	columns := strings.Split(spec.Keys, ",")
	if spec.Include != "" {
		columns = append(columns, strings.Split(spec.Include, ",")...)
	}
	for i, key := range columns {
		column := strings.TrimSpace(key)
		if !widthColumn.MatchString(column) {
			return -1
		}
		if column[0] == '"' {
			column = strings.ReplaceAll(column[1:len(column)-1], `""`, `"`)
		}
		columns[i] = column
	}
	var estimate float64
	err = e.usageRow(ctx, indexEstimateSQL, spec.TableSchema, spec.TableName, columns).Scan(&estimate)
	if err != nil || estimate < 0 || estimate >= math.MaxInt64 || math.IsNaN(estimate) {
		return -1
	}
	return int64(math.Ceil(estimate))
}

const indexEstimateSQL = `/* pg_sage executor */
 SELECT c.reltuples::float8 * (sum(s.avg_width)::float8 + 16) / 0.9
 FROM pg_catalog.pg_class c
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 CROSS JOIN unnest($3::text[]) k(col)
 JOIN pg_catalog.pg_stats s ON s.schemaname=n.nspname AND s.tablename=c.relname
  AND s.attname=k.col AND NOT s.inherited
 WHERE c.relname=$2 AND c.relkind IN ('r','m') AND c.reltuples>=0
 AND CASE WHEN $1::text='' THEN pg_catalog.pg_table_is_visible(c.oid)
          ELSE n.nspname=$1 END
 GROUP BY c.oid
 HAVING count(*)=cardinality($3::text[])`
