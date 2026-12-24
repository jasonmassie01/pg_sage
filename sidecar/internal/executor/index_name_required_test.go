package executor

import (
	"errors"
	"strings"
	"testing"
)

// Validation is deterministic, with no connections or mutable state.
func TestIndexRequiresNameForUndo(t *testing.T) {
	for _, sql := range []string{
		"CREATE INDEX CONCURRENTLY ON public.orders (id)",
		"CREATE UNIQUE INDEX ON public.orders (id)",
		"CREATE INDEX\n ON public.orders (id)",
	} {
		err := ValidateExecutorSQL(sql)
		if !errors.Is(err, ErrDisallowedSQL) || !strings.Contains(err.Error(), "needs a name") {
			t.Errorf("unnamed %q: %v", sql, err)
		}
	}
	for _, name := range []string{"orders_id", `"ON"`, `"has space"`} {
		sql := "CREATE INDEX CONCURRENTLY " + name + " ON public.orders (id)"
		if err := ValidateExecutorSQL(sql); err != nil {
			t.Errorf("named %q: %v", sql, err)
		}
	}
}
