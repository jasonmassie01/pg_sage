package permission

import (
	"github.com/pg-sage/sidecar/internal/pgconf"
	"strings"
)

// StatementFacts is called on validated SQL only. It cannot establish size,
// effective grants, session state or a rollback, so it never asserts them.
func StatementFacts(kind, sql string) Facts {
	switch kind {
	case "create_index_concurrently":
		words := strings.Fields(strings.ToUpper(sql))
		if len(words) < 4 || words[0] != "CREATE" {
			return Facts{}
		}
		pos := 1
		if words[1] == "UNIQUE" {
			pos++
		}
		if words[pos] != "INDEX" {
			return Facts{}
		}
		return Facts{NotUnique: pos == 1, Concurrently: words[pos+1] == "CONCURRENTLY"}
	case "set_table_autovacuum":
		stmt, ok := pgconf.ParseAlterTableReloptions(sql)
		if !ok || len(stmt.Options) == 0 {
			return Facts{}
		}
		for _, option := range stmt.Options {
			if strings.TrimPrefix(option.Key, "toast.") == "autovacuum_enabled" {
				return Facts{}
			}
		}
		return Facts{KeepsCleanup: true}
	}
	return Facts{}
}
