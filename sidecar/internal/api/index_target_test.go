package api

import (
	"testing"
)

func TestExecutedIndexTargetUsesParsedSchemaAndTable(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want string
	}{
		{"CREATE INDEX CONCURRENTLY x ON public.order_items(order_id)", `"public"."order_items"`},
		{`CREATE UNIQUE INDEX "new.index" ON "real database"."ordered ""items""" (id)`,
			`"real database"."ordered ""items"""`},
		{"CREATE INDEX i ON t(i)", `"t"`},
		{"CREATE INDEX x ON ", ""},
		{"CREATE INDEX x ON s.t(id); DROP TABLE t", ""},
		{"DROP INDEX public.i", ""},
		{"", ""},
	} {
		row := map[string]any{"sql_executed": tc.sql}
		nameExecutedIndexTarget(row)
		if got, _ := row["index_target"].(string); got != tc.want {
			t.Errorf("target for %q = %q, want %q", tc.sql, got, tc.want)
		}
	}
}
