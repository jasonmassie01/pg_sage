package executor

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

const observedDDL = "CREATE INDEX idx_b ON public.orders (status)"

// Read only live IDs. A positive test that merely takes a rollback by name
// would also pass if the target were silently rebound before approval.
func observedIDs(t *testing.T, f twinFixture) string {
	t.Helper()
	var ids string
	err := f.pool.QueryRow(t.Context(), `SELECT jsonb_build_object(
        'drop_index_oid',i.indexrelid::bigint, 'table_oid',i.indrelid::bigint,
        'database_oid',d.oid::bigint)::text FROM pg_catalog.pg_index i
        CROSS JOIN pg_catalog.pg_database d WHERE d.datname=current_database()
        AND i.indexrelid='public.idx_b'::regclass`).Scan(&ids)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func agedIndex(t *testing.T) twinFixture {
	t.Helper()
	f := newIndexDropFixture(t, observedDDL)
	f.e.unusedNow = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	return f
}

func TestObservedDropIdentity(t *testing.T) {
	f := agedIndex(t)
	for _, mutation := range []struct {
		name, field string
		value       any
	}{
		{"legacy", "", nil},
		{"missing index", "drop_index_oid", nil},
		{"missing database", "database_oid", nil},
		{"missing table", "table_oid", nil},
		{"zero", "drop_index_oid", 0},
		{"negative", "database_oid", -1},
		{"float", "table_oid", 0.1},
		{"too large", "table_oid", int64(1) << 32},
		{"invalid", "database_oid", "abc"},
		{"wrong table", "table_oid", 1},
		{"wrong database", "database_oid", 1},
		{"wrong index", "drop_index_oid", 1},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			f.reset(t, observedDDL)
			live := observedIDs(t, f)
			facts := map[string]any{}
			if mutation.field != "" {
				if err := json.Unmarshal([]byte(live), &facts); err != nil {
					t.Fatal(err)
				}
				delete(facts, mutation.field)
				if mutation.value != nil {
					facts[mutation.field] = mutation.value
				}
			}
			raw, err := json.Marshal(facts)
			if err != nil {
				t.Fatal(err)
			}
			id := f.finding(t, "unused_index", "idx_b", string(raw))
			action, err := f.approve(t, id, "idx_b")
			if !errors.Is(err, ErrIndexDropRefused) || action != 0 || !f.has(t, "idx_b") ||
				observedIDs(t, f) != live {
				t.Fatalf("approval %d: %v, want identity refusal and original index", action, err)
			}
		})
	}
}

func TestObservedDropSameDefinitionNewIndex(t *testing.T) {
	f := agedIndex(t)
	before := observedIDs(t, f)
	id := f.finding(t, "unused_index", "idx_b", before)
	mustExec(t, f.pool, t.Context(), "ALTER INDEX public.idx_b RENAME TO idx_prior")
	mustExec(t, f.pool, t.Context(), observedDDL)
	after := observedIDs(t, f)
	if before == after {
		t.Fatal("fixture did not replace the index")
	}
	action, err := f.approve(t, id, "idx_b")
	if !errors.Is(err, ErrIndexDropRefused) || action != 0 || !f.has(t, "idx_prior") ||
		!f.has(t, "idx_b") || observedIDs(t, f) != after {
		t.Fatalf("expected exact object refusal, got %d %v", action, err)
	}
}

func TestObservedDropRecovery(t *testing.T) {
	f := agedIndex(t)
	id := f.finding(t, "unused_index", "idx_b", observedIDs(t, f))
	def := indexDef(t, t.Context(), f.pool, "idx_b")
	action, err := f.approve(t, id, "idx_b")
	if err != nil || action <= 0 || f.has(t, "idx_b") {
		t.Fatalf("approved drop = %d %v", action, err)
	}
	if err := f.e.RollbackAction(t.Context(), action, "restore approved index"); err != nil {
		t.Fatal(err)
	}
	if got := indexDef(t, t.Context(), f.pool, "idx_b"); got == "" || got != def {
		t.Fatalf("restored %q, want %q", got, def)
	}
}

func TestObservedDropLastCheck(t *testing.T) {
	for _, phase := range []string{"beforeCheck", "beforeDrop"} {
		t.Run(phase, func(t *testing.T) {
			f := agedIndex(t)
			before := observedIDs(t, f)
			id := f.finding(t, "unused_index", "idx_b", before)
			var replacement string
			swap := func(ctx context.Context) error {
				_, err := f.pool.Exec(ctx, `ALTER INDEX public.idx_b RENAME TO idx_prior;
                    CREATE INDEX idx_b ON public.orders(code)`)
				if err != nil {
					return err
				}
				replacement = observedIDs(t, f)
				return nil
			}
			if phase == "beforeCheck" {
				f.e.indexDropHooks.beforeCheck = swap
			} else {
				f.e.indexDropHooks.beforeDrop = swap
			}
			action, err := f.approve(t, id, "idx_b")
			if replacement == "" || replacement == before || action > 0 ||
				!errors.Is(err, ErrIndexDropRefused) || !f.has(t, "idx_prior") ||
				!f.has(t, "idx_b") || observedIDs(t, f) != replacement {
				t.Fatalf("swap %s, action %d: %v, want replacement intact", replacement, action, err)
			}
		})
	}
}
