package agenttools

import (
	"context"
	"fmt"

	"github.com/pg-sage/sidecar/internal/extschema"
	"github.com/pg-sage/sidecar/internal/optimizer"
	"github.com/pg-sage/sidecar/internal/sqlast"
	"github.com/pg-sage/sidecar/internal/workload"
)

const defaultWhatIfLimit = 5

type whatIfTarget struct {
	relation    sqlast.QualifiedName
	unambiguous bool
	coveredBy   string
}

// Compare valid definitions only. A partial, invalid, pending, or differently
// ordered index cannot be claimed as covering this suggestion.
const whatIfExistingSQL = `/* pg_sage */WITH matches AS (
 SELECT c.oid,n.nspname,pg_catalog.pg_table_is_visible(c.oid) AS visible,
 count(*) OVER () AS n
 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON c.relnamespace=n.oid
 WHERE c.relname=$1 AND c.relkind IN ('r','p','v','m','f'))
 SELECT m.nspname::text,m.n=1 AND m.visible,
 i.relname::text, pg_catalog.pg_get_indexdef(x.indexrelid)
 FROM matches m LEFT JOIN pg_catalog.pg_index x ON x.indrelid=m.oid
 AND x.indisvalid AND x.indisready AND x.indislive
 LEFT JOIN pg_catalog.pg_class i ON i.oid=x.indexrelid
 WHERE (m.nspname=$2 AND $2::text<>'') OR ($2::text='' AND m.visible)
 ORDER BY i.relname LIMIT 200`

func (t *Tools) whatIfTarget(ctx context.Context, ddl string) (whatIfTarget, error) {
	var target whatIfTarget
	if !sqlast.Available() {
		return target, nil
	}
	stmts, err := sqlast.InspectStatements(ddl)
	if err != nil || len(stmts) != 1 || stmts[0].Kind != sqlast.KindCreateIndex ||
		len(stmts[0].Relations) != 1 {
		return target, invalid("expected one CREATE INDEX on a table")
	}
	table := stmts[0].Relations[0]
	rows, err := t.pool.Query(ctx, whatIfExistingSQL, table.Name, table.Schema)
	if err != nil {
		return target, fmt.Errorf("look up index target: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var schema string
		var name, definition *string
		if err := rows.Scan(&schema, &target.unambiguous, &name, &definition); err != nil {
			return target, err
		}
		target.relation = sqlast.QualifiedName{Schema: schema, Name: table.Name}
		if definition != nil && name != nil && sqlast.IndexEquivalentForAdvice(ddl, *definition) {
			target.coveredBy = schema + "." + *name
			break
		}
	}
	return target, rows.Err()
}

func referencesWhatIfTable(sql string, table sqlast.QualifiedName, unambiguous bool) bool {
	search, ok := optimizer.SearchPart(sql)
	if !ok || workload.Excluded(sql) {
		return false
	}
	stmts, err := sqlast.InspectStatements(search)
	if err != nil || len(stmts) != 1 {
		return false
	}
	for _, r := range stmts[0].Relations {
		if r == table || (unambiguous && r.Schema == "" && r.Name == table.Name) {
			return true
		}
	}
	return false
}

// Prefilter by literal table name, never as a wildcard. Parse before accepting
// a statement so aliases, comments, literals and other schemas cannot match.
func (t *Tools) sampleWhatIf(ctx context.Context, target whatIfTarget,
) ([]optimizer.QueryInfo, error) {
	rel, err := extschema.StatementsRel(ctx, t.pool, "pg_stat_statements")
	if err != nil {
		return nil, statementsError(err)
	}
	sql := `/* pg_sage */ SELECT ` + statementColumns + ` FROM ` + rel + `
 WHERE dbid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
 AND queryid IS NOT NULL AND queryid<>0 AND calls>0
 AND octet_length(query)<=100000 AND strpos(lower(query),lower($1))>0
 AND (` + workload.AdviceSQL("query") + `)
 GROUP BY queryid ORDER BY sum(total_exec_time) DESC,queryid LIMIT $2`
	rows, err := t.pool.Query(ctx, sql, target.relation.Name, maxTopScan)
	if err != nil {
		return nil, statementsError(err)
	}
	defer rows.Close()
	var queries []optimizer.QueryInfo
	for rows.Next() {
		var s statement
		if err := rows.Scan(&s.ID, &s.Text, &s.Calls, &s.TotalTimeMs, &s.Rows); err != nil {
			return nil, fmt.Errorf("read index preview workload: %w", err)
		}
		if t.opts.Excluded(s.Text) || !referencesWhatIfTable(s.Text, target.relation,
			target.unambiguous) {
			continue
		}
		queries = append(queries, optimizer.QueryInfo{QueryID: s.ID, Text: s.Text, Calls: s.Calls,
			MeanTimeMs: s.meanMs(), TotalTimeMs: s.TotalTimeMs})
		if len(queries) == defaultWhatIfLimit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, statementsError(err)
	}
	return queries, nil
}
