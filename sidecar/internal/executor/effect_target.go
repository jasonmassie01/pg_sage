package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/extstats"
	"github.com/pg-sage/sidecar/internal/store"
)

// Target is part of the approved operation. The name identifies a resource
// across retries. OIDs and column identities anchor one approved incarnation.
type effectTarget struct {
	Exposure    *exposureProof    `json:"exposure,omitempty"`
	Kind        string            `json:"kind"`
	Object      string            `json:"object"`
	Present     bool              `json:"present"`
	ObjectOID   uint32            `json:"object_oid,omitempty"`
	ObjectShape string            `json:"object_shape,omitempty"`
	DatabaseOID uint32            `json:"database_oid"`
	TableOID    uint32            `json:"table_oid"`
	TableShape  string            `json:"table_shape,omitempty"`
	Statistics  *StatisticsTarget `json:"statistics,omitempty"`
}

func (t effectTarget) digest() string {
	if t.Kind == "" {
		return ""
	}
	data, _ := json.Marshal(t) // fixed catalog fields only
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (t effectTarget) key() string {
	if t.Kind == "" {
		return ""
	}
	return t.Kind + ":" + t.Object
}

func typedTargetSQL(sql string) bool {
	return exposureActionType(sql) != "" || isIndexCreation(sql) ||
		isDropActionSQL(sql) || extstats.IsCreate(sql) || extstats.IsDrop(sql) ||
		maintenanceRelation(sql) != ""
}

func readEffectTarget(ctx context.Context, pool *pgxpool.Pool, sql string) (
	effectTarget, error) {
	if stmt, ok := parseExposureSQL(sql); ok {
		return exposureEffectTarget(ctx, pool, stmt)
	}
	if create, _, ok := replaceGateParts(sql); ok {
		sql = create
	}
	switch {
	case extstats.IsCreate(sql), extstats.IsDrop(sql):
		return readStatisticsTarget(ctx, pool, sql)
	case isIndexCreation(sql), isDropActionSQL(sql):
		return readIndexTarget(ctx, pool, sql)
	}
	if name := maintenanceRelation(sql); name != "" {
		return readMaintenanceRelation(ctx, pool, name)
	}
	return effectTarget{}, nil
}

// Include the relation incarnation even for maintenance without an inverse.
// Read catalog rows directly. Looking up a regclass by name could wait on the
// very DDL lock that the approved maintenance statement is required to bound.
func readMaintenanceRelation(ctx context.Context, pool *pgxpool.Pool, name string) (
	effectTarget, error) {
	t := effectTarget{Kind: "maintenance", Object: name}
	var schema, relation string
	err := pool.QueryRow(ctx, `/* pg_sage executor */
 WITH obj AS (SELECT pg_catalog.parse_ident($1) AS parts)
 SELECT c.oid,n.nspname,c.relname,
        jsonb_build_array(c.relfilenode,c.reloptions,c.relkind,i.indrelid,i.indisvalid,
          i.indisready,i.indkey::text,i.indexprs::text,i.indpred::text)::text
 FROM obj JOIN pg_catalog.pg_class c ON c.relname=parts[cardinality(parts)]
 JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 LEFT JOIN pg_catalog.pg_index i ON i.indexrelid=c.oid
 WHERE (cardinality(parts)=2 AND n.nspname=parts[1])
    OR (cardinality(parts)=1 AND pg_catalog.pg_table_is_visible(c.oid))`,
		name).Scan(&t.ObjectOID, &schema, &relation, &t.ObjectShape)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return t, fmt.Errorf("maintenance target: %w", err)
	}
	if err == nil {
		t.Object = pgx.Identifier{schema, relation}.Sanitize()
		t.Present = true
	}
	err = pool.QueryRow(ctx, indexTableShapeSQL, "", t.ObjectOID).
		Scan(&t.DatabaseOID, &t.TableOID, &t.TableShape)
	return t, err
}

func maintenanceRelation(sql string) string {
	fields := relationTokens(normalizeSQLText(sql))
	if len(fields) < 2 {
		return ""
	}
	i := skipParenGroup(fields, 1)
	switch strings.ToUpper(fields[0]) {
	case "VACUUM":
		i = skipWords(fields, i, "FULL", "FREEZE", "VERBOSE", "ANALYZE", "ONLY")
	case "ANALYZE":
		i = skipWords(fields, i, "VERBOSE", "ONLY")
	case "REINDEX":
		if i >= len(fields) || !containsFold([]string{"TABLE", "INDEX"}, fields[i]) {
			return ""
		}
		i = skipWords(fields, i+1, "CONCURRENTLY")
	default:
		return ""
	}
	if i >= len(fields) || isRelationPunct(fields[i]) {
		return ""
	}
	return fields[i]
}

func readIndexTarget(ctx context.Context, pool *pgxpool.Pool, sql string) (
	effectTarget, error) {
	t := effectTarget{Kind: "index"}
	var table string
	if schema, rel, name, _, ok := parsedIndex(sql); ok {
		if schema == "" {
			schema = "public"
		}
		table = pgx.Identifier{schema, rel}.Sanitize()
		if name == "" {
			_, name, _ = createIndexName(sql)
		}
		if name != "" {
			t.Object = pgx.Identifier{schema, name}.Sanitize()
		}
	} else if object, ok := droppedIndexTarget(sql); ok {
		parts, ok := splitRelationName(object)
		if !ok {
			return t, errTargetChanged
		}
		for i := range parts {
			if !parts[i].quoted {
				parts[i].text = strings.ToLower(parts[i].text)
			}
		}
		t.Object = pgx.Identifier{parts[0].text, parts[1].text}.Sanitize()
	} else {
		return t, fmt.Errorf("%w: cannot resolve index operation", errTargetChanged)
	}
	if t.Object != "" {
		err := pool.QueryRow(ctx, `/* pg_sage executor */ SELECT c.oid, COALESCE(i.indrelid,0),
   `+createdIndexShapeSQL, t.Object).Scan(&t.ObjectOID, &t.TableOID, &t.ObjectShape)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return t, fmt.Errorf("read index: %w", err)
		}
		t.Present = err == nil
	} else {
		// An anonymous build has no drop authority. Fence the table.
		t.Object = "anonymous:" + table
	}
	err := pool.QueryRow(ctx, indexTableShapeSQL, table, t.TableOID).
		Scan(&t.DatabaseOID, &t.TableOID, &t.TableShape)
	if err != nil {
		return t, fmt.Errorf("read index table: %w", err)
	}
	return t, nil
}

// Avoid pg_get_indexdef here. A conflicting DDL lock must remain bounded
// by the actual statement's lock ceiling.
const indexTableShapeSQL = `/* pg_sage executor */ SELECT d.oid,COALESCE(c.oid,0),
  jsonb_build_array(c.relowner,c.relkind,c.relnamespace,c.relname,
    (SELECT jsonb_agg(jsonb_build_array(a.attnum,a.attname,a.atttypid,
       a.atttypmod,a.attcollation,a.attnotnull) ORDER BY a.attnum)
     FROM pg_catalog.pg_attribute a WHERE a.attrelid=c.oid
      AND a.attnum>0 AND NOT a.attisdropped))::text
 FROM pg_catalog.pg_database d LEFT JOIN pg_catalog.pg_class c
   ON c.oid=CASE WHEN $1::text='' THEN $2::oid ELSE pg_catalog.to_regclass($1)::oid END
 WHERE d.datname=current_database()`

func readStatisticsTarget(ctx context.Context, pool *pgxpool.Pool, sql string) (
	effectTarget, error) {
	t := effectTarget{Kind: "statistics"}
	var schema, name string
	if extstats.IsCreate(sql) {
		c, err := extstats.ParseCreate(sql)
		if err != nil {
			return t, err
		}
		schema, name = c.Schema.Name, c.Name.Name
		st, err := CaptureStatisticsTarget(ctx, pool, c.TableSchema.Name, c.Table.Name, c.Columns)
		if err != nil {
			return t, err
		}
		t.Statistics, t.TableOID, t.DatabaseOID = &st, st.TableOID, st.DatabaseOID
	} else {
		d, err := extstats.ParseDrop(sql)
		if err != nil {
			return t, err
		}
		schema, name = d.Schema.Name, d.Name.Name
	}
	t.Object = pgx.Identifier{schema, name}.Sanitize()
	var ownerTable uint32
	err := pool.QueryRow(ctx, `/* pg_sage executor */ SELECT s.oid,s.stxrelid,
   jsonb_build_array(s.stxowner,s.stxkeys::text,s.stxkind::text,s.stxstattarget)::text,
   d.oid FROM pg_catalog.pg_statistic_ext s
   JOIN pg_catalog.pg_namespace n ON n.oid=s.stxnamespace
   JOIN pg_catalog.pg_database d ON d.datname=current_database()
   WHERE n.nspname=$1 AND s.stxname=$2`, schema, name).
		Scan(&t.ObjectOID, &ownerTable, &t.ObjectShape, &t.DatabaseOID)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, nil
	}
	if err != nil {
		return t, fmt.Errorf("read statistics object: %w", err)
	}
	t.Present = true
	if t.Statistics == nil {
		t.TableOID = ownerTable
	}
	return t, nil
}

func (e *Executor) captureEffectTarget(ctx context.Context, sql string,
	before map[string]any) error {
	if a, ok := queuedValidation(ctx); ok {
		return captureValidation(ctx, e.pool, a, before)
	}
	target, err := readEffectTarget(ctx, e.pool, sql)
	if err != nil {
		return err
	}
	if target.Kind == "" {
		return nil
	}
	a, _ := ctx.Value(approvedProposalKey{}).(store.QueuedAction)
	if !pilotStep(a) && a.PreconditionHash != "" && target.digest() != a.PreconditionHash {
		return errTargetChanged
	}
	if r := statisticsRun(ctx); r != nil && !r.Rollback {
		if target.Statistics == nil || !reflect.DeepEqual(*target.Statistics, r.Target) {
			return fmt.Errorf("%w: statistics table or column identity changed", errTargetChanged)
		}
	}
	if target.Exposure != nil {
		before["exposure_prior"] = *target.Exposure
	}
	if target.Kind == "maintenance" {
		before["recovery_limit"] = "cannot restore prior planner statistics or undo maintenance"
	}
	before["effect_target"] = target
	return nil
}
