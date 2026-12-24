package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/policy"
)

// CHG-04 Do 1: every path that drops an index makes the check. The approval
// path is in index_drop_check_db_test.go; here are the executor cycle, the
// custodian and the replacement of one index by a wider one.

// cycleDrop runs the drop as the executor cycle does for a finding that the
// policy allows without a question.
func (f twinFixture) cycleDrop(t *testing.T, category, index, detail string) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Trust.Level = "autonomous"
	f.e.cfg = cfg
	f.e.WithPolicyGate(fixedGate{verdict: policy.VerdictExecute,
		decisionID: recordCustodianDecision(t, t.Context(), f.pool, "drop", index)})
	f.finding(t, category, index, detail)
	f.e.processFinding(t.Context(), analyzer.Finding{Category: category, Severity: "warning",
		ObjectType: "index", ObjectIdentifier: "public." + index, Title: "drop " + index,
		Detail: detailMap([]byte(detail)), RecommendedSQL: dropStatement(index),
		RollbackSQL: indexDef(t, t.Context(), f.pool, index) + ";", ActionRisk: "safe",
	}, false, nil)
}

func (f twinFixture) lastOutcome(t *testing.T) string {
	t.Helper()
	var outcome string
	if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE((SELECT outcome FROM
		sage.action_log ORDER BY id DESC LIMIT 1), 'none')`).Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	return outcome
}

func TestIndexDropPaths_ExecutorCycle(t *testing.T) {
	f := newIndexDropFixture(t)
	pair := []string{"CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)"}

	t.Run("kept copy is gone: nothing runs and nothing is recorded", func(t *testing.T) {
		f.reset(t, pair[1])
		f.cycleDrop(t, "duplicate_index", "idx_b", dropA)
		if !f.has(t, "idx_b") || f.lastOutcome(t) != "none" {
			t.Fatalf("idx_b %t, last action %s", f.has(t, "idx_b"), f.lastOutcome(t))
		}
	})
	t.Run("kept copy is there: the drop runs", func(t *testing.T) {
		f.reset(t, pair...)
		f.cycleDrop(t, "duplicate_index", "idx_b", dropA)
		if f.has(t, "idx_b") || !f.has(t, "idx_a") || f.lastOutcome(t) != "monitoring" {
			t.Fatalf("idx_a %t idx_b %t, last action %s", f.has(t, "idx_a"),
				f.has(t, "idx_b"), f.lastOutcome(t))
		}
	})
	t.Run("kept copy goes meanwhile: built back", func(t *testing.T) {
		f.reset(t, pair...)
		f.e.recentActions = map[string]time.Time{}
		f.e.indexDropHooks.beforeDrop = func(ctx context.Context) error {
			_, err := f.pool.Exec(ctx, "DROP INDEX public.idx_a")
			return err
		}
		defer func() { f.e.indexDropHooks.beforeDrop = nil }()
		f.cycleDrop(t, "duplicate_index", "idx_b", dropA)
		if !f.has(t, "idx_b") || f.lastOutcome(t) != "rolled_back" {
			t.Fatalf("idx_b %t, last action %s, want it built back", f.has(t, "idx_b"),
				f.lastOutcome(t))
		}
	})
}

func TestIndexDropPaths_Custodian(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE UNIQUE INDEX idx_u ON public.orders (code)")
	err := f.e.executeCustodianSQL(t.Context(), dropStatement("idx_u"),
		ActionPolicyDecision{}, map[string]any{})
	assertDropRefused(t, f, err, "idx_u", "keeps duplicate rows out")
}

// A replacement checks the index it is going to drop before it builds the
// new one, and looks at both once more in the session that drops.
func TestIndexDropPaths_Replacement(t *testing.T) {
	const wide = "CREATE INDEX idx_wide ON public.orders (status, code)"
	plan := func(t *testing.T, f twinFixture) *indexReplaceRecord {
		t.Helper()
		def := indexDef(t, t.Context(), f.pool, "idx_b")
		p, err := ParseIndexReplace(strings.Replace(wide, "INDEX", "INDEX CONCURRENTLY", 1)+
			";\nDROP INDEX CONCURRENTLY public.idx_b;",
			strings.Replace(def, "INDEX", "INDEX CONCURRENTLY", 1)+
				";\nDROP INDEX CONCURRENTLY IF EXISTS public.idx_wide;")
		if err != nil {
			t.Fatal(err)
		}
		rec := &indexReplaceRecord{Plan: p, OldDefinition: def}
		for name, oid := range map[string]*int64{"public.idx_b": &rec.OldOID,
			"public.idx_wide": &rec.NewOID} {
			if *oid, err = f.e.indexOID(t.Context(), name); err != nil {
				t.Fatal(err)
			}
		}
		return rec
	}
	f := newIndexDropFixture(t)

	t.Run("both are fine", func(t *testing.T) {
		f.reset(t, "CREATE INDEX idx_b ON public.orders (status)", wide)
		if err := f.e.dropReplaced(t.Context(), plan(t, f), ActionPolicyDecision{}); err != nil ||
			f.has(t, "idx_b") {
			t.Fatalf("drop = %v", err)
		}
	})
	t.Run("the old one became the replica identity", func(t *testing.T) {
		f.reset(t, "CREATE UNIQUE INDEX idx_b ON public.orders (code)",
			"ALTER TABLE public.orders REPLICA IDENTITY USING INDEX idx_b", wide)
		_, _, err := f.e.checkReplacedIndex(t.Context(), plan(t, f))
		assertDropRefused(t, f, err, "idx_b", "replica identity")
	})
	t.Run("the new one goes before the drop", func(t *testing.T) {
		f.reset(t, "CREATE INDEX idx_b ON public.orders (status)", wide)
		rec := plan(t, f)
		mustExec(t, f.pool, t.Context(), "DROP INDEX public.idx_wide")
		err := f.e.dropReplaced(t.Context(), rec, ActionPolicyDecision{})
		assertDropRefused(t, f, err, "idx_b", "is gone, so `idx_b` stays")
	})
	t.Run("the new one goes during the drop", func(t *testing.T) {
		f.reset(t, "CREATE INDEX idx_b ON public.orders (status)", wide)
		f.e.indexDropHooks.beforeDrop = func(ctx context.Context) error {
			_, err := f.pool.Exec(ctx, "DROP INDEX public.idx_wide")
			return err
		}
		defer func() { f.e.indexDropHooks.beforeDrop = nil }()
		err := f.e.dropReplaced(t.Context(), plan(t, f), ActionPolicyDecision{})
		// Left open: ResumeIndexReplaces restores the old index next cycle.
		if !errors.Is(err, ErrIndeterminate) {
			t.Fatalf("drop = %v, want the replacement left open", err)
		}
	})
}
