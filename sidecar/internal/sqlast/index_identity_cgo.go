//go:build cgo

package sqlast

import (
	pg_query "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// IndexIdentity reads the server's normalized identifiers before any text
// normalization. An unnamed index can never authorize a name-based inverse.
func IndexIdentity(sql string) (schema, table, name string, conditional, ok bool) {
	stmt := oneIndex(sql)
	if stmt == nil {
		return
	}
	relation := stmt.GetRelation()
	return relation.GetSchemaname(), relation.GetRelname(), stmt.GetIdxname(),
		stmt.GetIfNotExists(), true
}

func oneIndex(sql string) *pg_query.IndexStmt {
	parsed, err := pg_query.Parse(sql, pg_query.ParseDefault)
	if err != nil || len(parsed.GetStmts()) != 1 {
		return nil
	}
	return parsed.GetStmts()[0].GetStmt().GetIndexStmt()
}

// SameIndex compares parsed definitions, ignoring byte offsets and execution
// modifiers. Values, quoted identifiers and all semantic clauses are retained.
func SameIndex(a, b string) bool {
	return sameParsedIndex(oneIndex(a), oneIndex(b))
}

// IndexEquivalentForAdvice ignores the index name, never the table or definition.
// Execution, rollback and identity checks must continue using SameIndex.
func IndexEquivalentForAdvice(a, b string) bool {
	x, y := oneIndex(a), oneIndex(b)
	if x == nil || y == nil {
		return false
	}
	x.Idxname, y.Idxname = "", ""
	return sameParsedIndex(x, y)
}

func sameParsedIndex(x, y *pg_query.IndexStmt) bool {
	if x == nil || y == nil {
		return false
	}
	for _, stmt := range []*pg_query.IndexStmt{x, y} {
		stmt.Concurrent = false
		stmt.IfNotExists = false
		walk(stmt.ProtoReflect(), func(msg protoreflect.Message) bool {
			if field := msg.Descriptor().Fields().ByName("location"); field != nil {
				msg.Clear(field)
			}
			return true
		})
	}
	return proto.Equal(x, y)
}
