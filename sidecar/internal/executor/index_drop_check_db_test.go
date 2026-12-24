package executor

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
)

// CHG-04: every reason not to drop, each on real PostgreSQL through the
// path an approval takes (ExecuteManual), with the sentence a person reads.

const dropA = `{"drop_index":"public.idx_b","keep_index":"public.idx_a"}`

func assertDropRefused(t *testing.T, f twinFixture, err error, index string, want string) {
	t.Helper()
	if !errors.Is(err, ErrIndexDropRefused) || !strings.Contains(err.Error(), want) {
		t.Fatalf("drop of %s = %v, want it refused with %q", index, err, want)
	}
	if ManualExecuteStatus(err) != http.StatusConflict {
		t.Fatalf("status = %d, want 409", ManualExecuteStatus(err))
	}
	if !f.has(t, index) {
		t.Fatalf("%s was dropped although the drop was refused", index)
	}
}

// Accept 3 and Do 2: an index that enforces something, or that PostgreSQL
// needs, stays whatever the finding says.
func TestIndexDropCheck_NeverDropped(t *testing.T) {
	cases := []struct {
		name, setup, index, category, detail, want string
	}{
		{"primary", "", "orders_pkey", "duplicate_index",
			`{"keep_index":"public.idx_a"}`, "`idx_a` was the copy to keep, and it is gone"},
		{"primary unused", "", "orders_pkey", "other", "{}", "is the primary key of its table"},
		{"unique", "CREATE UNIQUE INDEX idx_u ON public.orders (code)", "idx_u", "other", "{}",
			"`idx_u` keeps duplicate rows out"},
		{"unique with a plain copy", "CREATE UNIQUE INDEX idx_u ON public.orders (code);" +
			"CREATE INDEX idx_a ON public.orders (code)", "idx_u", "duplicate_index",
			`{"keep_index":"public.idx_a"}`, "`idx_u` keeps duplicate rows out"},
		{"foreign key target", "CREATE UNIQUE INDEX idx_u ON public.orders (code);" +
			"CREATE UNIQUE INDEX idx_a ON public.orders (code);" +
			"CREATE TABLE public.lines (code text REFERENCES public.orders (code))", "",
			"duplicate_index", "", "is what the foreign key `lines_code_fkey` of table `lines`"},
		{"replica identity", "CREATE UNIQUE INDEX idx_u ON public.orders (code);" +
			"CREATE UNIQUE INDEX idx_a ON public.orders (code);" +
			"ALTER TABLE public.orders REPLICA IDENTITY USING INDEX idx_u", "idx_u",
			"duplicate_index", `{"keep_index":"public.idx_a"}`, "replica identity"},
		{"exclusion", "ALTER TABLE public.orders ADD CONSTRAINT no_twice EXCLUDE USING btree " +
			"(status WITH =); CREATE INDEX idx_a ON public.orders (status)", "no_twice",
			"duplicate_index", `{"keep_index":"public.idx_a"}`, "enforces an exclusion rule"},
		{"unique constraint", "ALTER TABLE public.orders ADD CONSTRAINT code_once UNIQUE (code);" +
			"CREATE UNIQUE INDEX idx_a ON public.orders (code)", "code_once", "duplicate_index",
			`{"keep_index":"public.idx_a"}`, "belongs to the constraint `code_once`"},
		{"partition", "CREATE TABLE public.ev (d int, a int) PARTITION BY RANGE (d);" +
			"CREATE TABLE public.ev_1 PARTITION OF public.ev FOR VALUES FROM (0) TO (9);" +
			"CREATE INDEX idx_p ON public.ev (a); CREATE INDEX idx_a ON public.ev_1 (a)",
			"ev_1_a_idx", "duplicate_index", `{"keep_index":"public.idx_a"}`,
			"part of an index on the whole partitioned table"},
	}
	f := newIndexDropFixture(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f.reset(t, strings.Split(c.setup, ";")...)
			index, detail := c.index, c.detail
			if index == "" { // the one of two equal indexes the key uses
				if err := f.pool.QueryRow(t.Context(), `SELECT conindid::regclass::text
					FROM pg_constraint WHERE conname = 'lines_code_fkey'`).
					Scan(&index); err != nil {
					t.Fatal(err)
				}
				other := map[string]string{"idx_u": "idx_a", "idx_a": "idx_u"}[index]
				detail = `{"keep_index":"public.` + other + `"}`
			}
			_, err := f.approve(t, f.finding(t, c.category, index, detail), index)
			assertDropRefused(t, f, err, index, c.want)
		})
	}
}

// Do 3: what the kept index must be to stand in for the dropped one.
func TestIndexDropCheck_KeptMustDoTheWork(t *testing.T) {
	const b = "CREATE INDEX idx_b ON public.orders (status);"
	cases := []struct {
		name, setup string
		ok          bool
		want        string
	}{
		{"equal", b + "CREATE INDEX idx_a ON public.orders (status)", true, ""},
		{"wider", b + "CREATE INDEX idx_a ON public.orders (status, code)", true, ""},
		{"without the condition", "CREATE INDEX idx_b ON public.orders (status) " +
			"WHERE id > 5; CREATE INDEX idx_a ON public.orders (status)", true, ""},
		{"same condition", "CREATE INDEX idx_b ON public.orders (status) WHERE id > 5;" +
			"CREATE INDEX idx_a ON public.orders (status) WHERE id > 5", true, ""},
		{"same expression", "CREATE INDEX idx_b ON public.orders (lower(status));" +
			"CREATE INDEX idx_a ON public.orders (lower(status), code)", true, ""},
		{"include in key", "CREATE INDEX idx_b ON public.orders (status) INCLUDE (code);" +
			"CREATE INDEX idx_a ON public.orders (status, code)", true, ""},
		{"exact unique copy", "CREATE UNIQUE INDEX idx_b ON public.orders (code);" +
			"CREATE UNIQUE INDEX idx_a ON public.orders (code)", true, ""},
		{"other order", b + "CREATE INDEX idx_a ON public.orders (code, status)", false, "work"},
		{"full reverse", b + "CREATE INDEX idx_a ON public.orders (status DESC)", true, ""},
		{"nulls still last", b + "CREATE INDEX idx_a ON public.orders " +
			"(status DESC NULLS LAST)", false, "work"},
		{"mixed order", "CREATE INDEX idx_b ON public.orders (status, code);" +
			"CREATE INDEX idx_a ON public.orders (status, code DESC)", false, "work"},
		{"all keys reversed", "CREATE INDEX idx_b ON public.orders (status, code);" +
			"CREATE INDEX idx_a ON public.orders (status DESC, code DESC)", true, ""},
		{"predicate implication", "CREATE INDEX idx_b ON public.orders (status) " +
			"WHERE code IS NULL AND id > 0; CREATE INDEX idx_a ON public.orders " +
			"(status) WHERE code IS NULL", true, ""},
		{"predicate disjunction", "CREATE INDEX idx_b ON public.orders (status) " +
			"WHERE code IS NULL OR id > 0; CREATE INDEX idx_a ON public.orders " +
			"(status) WHERE code IS NULL", false, "work"},
		{"operator class", b + "CREATE INDEX idx_a ON public.orders (status text_pattern_ops)",
			false, "work"},
		{"collation", b + `CREATE INDEX idx_a ON public.orders (status COLLATE "C")`, false,
			"work"},
		{"method", b + "CREATE INDEX idx_a ON public.orders USING hash (status)", false, "work"},
		{"condition", b + "CREATE INDEX idx_a ON public.orders (status) WHERE id > 5", false,
			"work"},
		{"expression", "CREATE INDEX idx_b ON public.orders (lower(status));" +
			"CREATE INDEX idx_a ON public.orders (upper(status))", false, "work"},
		{"include missing", "CREATE INDEX idx_b ON public.orders (status) INCLUDE (code);" +
			"CREATE INDEX idx_a ON public.orders (status)", false, "work"},
		{"wider unique", "CREATE UNIQUE INDEX idx_b ON public.orders (code);" +
			"CREATE UNIQUE INDEX idx_a ON public.orders (code, id)", false, "duplicate rows"},
		{"nulls not distinct", "ALTER TABLE public.orders ALTER code DROP NOT NULL;" +
			"CREATE UNIQUE INDEX idx_b ON public.orders (code) NULLS NOT DISTINCT;" +
			"CREATE UNIQUE INDEX idx_a ON public.orders (code)", false, "duplicate rows"},
	}
	f := newIndexDropFixture(t)
	var version int
	if err := f.pool.QueryRow(t.Context(), "SELECT current_setting('server_version_num')::int").
		Scan(&version); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.name == "nulls not distinct" && version < 150000 {
			// PostgreSQL 14 has no NULLS NOT DISTINCT. Test another unique rule instead.
			c.name = "unique with another condition"
			c.setup = "CREATE UNIQUE INDEX idx_b ON public.orders (code) WHERE id>5;" +
				"CREATE UNIQUE INDEX idx_a ON public.orders (code)"
		}
		t.Run(c.name, func(t *testing.T) {
			f.reset(t, strings.Split(c.setup, ";")...)
			_, err := f.approve(t, f.finding(t, "duplicate_index", "idx_b", dropA), "idx_b")
			if !c.ok {
				assertDropRefused(t, f, err, "idx_b", c.want)
				return
			}
			if err != nil || f.has(t, "idx_b") || !f.has(t, "idx_a") {
				t.Fatalf("drop = %v (idx_a %t, idx_b %t), want idx_b gone", err,
					f.has(t, "idx_a"), f.has(t, "idx_b"))
			}
		})
	}
}

// changesOfTheKept are the ways the copy to keep stops being one (accept 2).
var changesOfTheKept = map[string]struct{ sql, want string }{
	"unusable": {`UPDATE pg_index SET indisvalid = false
		WHERE indexrelid = 'public.idx_a'::regclass`, "it cannot be used now"},
	"replaced": {`ALTER INDEX public.idx_a RENAME TO idx_old;
		CREATE INDEX idx_a ON public.orders (status)`, "another index has its name now"},
	"another condition": {`DROP INDEX public.idx_a;
		CREATE INDEX idx_a ON public.orders (status) WHERE id > 5`,
		"another index has its name now"},
	"gone": {`DROP INDEX public.idx_a`, "`idx_a` was the copy to keep, and it is gone."},
}

func (f twinFixture) withKeptOID(t *testing.T, detail string) string {
	t.Helper()
	var out string
	if err := f.pool.QueryRow(t.Context(), `SELECT ($1::jsonb || jsonb_build_object(
		'keep_index_oid', 'public.idx_a'::regclass::oid::bigint))::text`, detail).
		Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Accept 2, before the click.
func TestIndexDropCheck_KeptChangedBeforeTheClick(t *testing.T) {
	for name, change := range changesOfTheKept {
		t.Run(name, func(t *testing.T) {
			f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
				"CREATE INDEX idx_b ON public.orders (status)")
			id := f.finding(t, "duplicate_index", "idx_b", f.withKeptOID(t, dropA))
			mustExec(t, f.pool, t.Context(), change.sql)
			_, err := f.approve(t, id, "idx_b")
			assertDropRefused(t, f, err, "idx_b", change.want)
			var refusal *IndexDropRefusal
			if !errors.As(err, &refusal) || refusal.Code() != "content_changed" {
				t.Fatalf("%v: want code content_changed", err)
			}
			var actions int
			if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.action_log`).
				Scan(&actions); err != nil || actions != 0 {
				t.Fatalf("action_log rows = %d (%v), want none", actions, err)
			}
		})
	}
}

// Accept 2, after the yes: the session that drops looks again.
func TestIndexDropCheck_KeptChangedAfterTheYes(t *testing.T) {
	wants := map[string]string{"unusable": "it cannot be used now", "gone": "it is gone",
		"replaced": "it has another name now", "another condition": "it is gone"}
	for name, change := range changesOfTheKept {
		t.Run(name, func(t *testing.T) {
			f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
				"CREATE INDEX idx_b ON public.orders (status)")
			f.e.indexDropHooks.beforeCheck = func(ctx context.Context) error {
				_, err := f.pool.Exec(ctx, change.sql)
				return err
			}
			id := f.finding(t, "duplicate_index", "idx_b", f.withKeptOID(t, dropA))
			_, err := f.approve(t, id, "idx_b")
			assertDropRefused(t, f, err, "idx_b", wants[name])
			var refusal *IndexDropRefusal
			if !errors.As(err, &refusal) || refusal.Code() != "changed_meanwhile" {
				t.Fatalf("%v: want code changed_meanwhile", err)
			}
			var outcome string
			if err := f.pool.QueryRow(t.Context(), `SELECT outcome FROM sage.action_log`).
				Scan(&outcome); err != nil || outcome != "failed" {
				t.Fatalf("outcome = %q (%v), want failed: it was approved and did not run",
					outcome, err)
			}
		})
	}
}

// Accept 4: the kept copy goes between the last check and the drop. The
// second read sees it, and the dropped index comes back.
func TestIndexDropCheck_KeptGoneDuringTheDropIsBuiltBack(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status) WITH (fillfactor = 70)")
	before := indexDef(t, t.Context(), f.pool, "idx_b")
	f.e.indexDropHooks.beforeDrop = func(ctx context.Context) error {
		_, err := f.pool.Exec(ctx, "DROP INDEX public.idx_a")
		return err
	}
	id := f.finding(t, "duplicate_index", "idx_b", dropA)
	actionID, err := f.approve(t, id, "idx_b")
	if !errors.Is(err, ErrDropUndone) || !strings.Contains(err.Error(),
		"`idx_a` was the copy to keep, and it is gone. pg_sage built `idx_b` back.") {
		t.Fatalf("approve = %d %v, want the drop taken back", actionID, err)
	}
	if after := indexDef(t, t.Context(), f.pool, "idx_b"); after == "" || after != before {
		t.Fatalf("idx_b = %q, want %q", after, before)
	}
	var outcome, reason string
	if err := f.pool.QueryRow(t.Context(), `SELECT outcome, COALESCE(rollback_reason, '')
		FROM sage.action_log WHERE id = $1`, actionID).Scan(&outcome, &reason); err != nil {
		t.Fatal(err)
	}
	if outcome != "rolled_back" || !strings.Contains(reason, "`idx_a` was the copy to keep") {
		t.Fatalf("outcome = %q (%q), want rolled_back with the reason", outcome, reason)
	}
}

// The same without an undo in the request: the drop records the live
// definition, so it can still be taken back.
func TestIndexDropCheck_BuiltBackWithoutASuppliedUndo(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)")
	before := indexDef(t, t.Context(), f.pool, "idx_b")
	f.e.indexDropHooks.beforeDrop = func(ctx context.Context) error {
		_, err := f.pool.Exec(ctx, "DROP INDEX public.idx_a")
		return err
	}
	operator := 1
	_, err := f.e.ExecuteManual(t.Context(), f.finding(t, "duplicate_index", "idx_b", dropA),
		dropStatement("idx_b"), "", &operator)
	if !errors.Is(err, ErrDropUndone) || indexDef(t, t.Context(), f.pool, "idx_b") != before {
		t.Fatalf("drop = %v, want idx_b built back", err)
	}
}

// Do 2: an unusable index enforces nothing, so it goes even when unique.
func TestIndexDropCheck_UnusableUniqueIndexGoes(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE UNIQUE INDEX idx_b ON public.orders (code)",
		"UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'public.idx_b'::regclass")
	if _, err := f.approve(t, f.finding(t, "invalid_index", "idx_b", "{}"), "idx_b"); err != nil ||
		f.has(t, "idx_b") {
		t.Fatalf("drop of an unusable index = %v (still there: %t)", err, f.has(t, "idx_b"))
	}
}

// Do 4, first half: a foreign key keeps one usable index. Two unused copies
// once excused each other (DETECT-14).
func TestIndexDropCheck_ForeignKeyKeepsAnIndex(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX fk_a ON public.orders (customer_id)",
		"CREATE INDEX fk_b ON public.orders (customer_id)",
		"CREATE INDEX fk_part ON public.orders (customer_id) WHERE id > 5")
	if _, err := f.approve(t, f.finding(t, "other", "fk_b", "{}"), "fk_b"); err != nil {
		t.Fatalf("first of two copies: %v", err)
	}
	_, err := f.approve(t, f.finding(t, "other", "fk_a", "{}"), "fk_a")
	assertDropRefused(t, f, err, "fk_a",
		"only index that supports the foreign key `orders_customer_id_fkey`")
	if _, err := f.approve(t, f.finding(t, "other", "fk_part", "{}"), "fk_part"); err != nil {
		t.Fatalf("a partial index supports no key: %v", err)
	}
}

// Do 4, second half: the copy an earlier drop relies on stays until the
// check of that drop has ended.
func TestIndexDropCheck_KeptForAnotherDrop(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)")
	first, err := f.approve(t, f.finding(t, "duplicate_index", "idx_b", dropA), "idx_b")
	if err != nil {
		t.Fatal(err)
	}
	id := f.finding(t, "other", "idx_a", "{}")
	_, err = f.approve(t, id, "idx_a")
	assertDropRefused(t, f, err, "idx_a", "`idx_a` was kept when `idx_b` was removed")
	mustExec(t, f.pool, t.Context(), "UPDATE sage.action_log SET outcome = 'success'")
	if _, err := f.approve(t, id, "idx_a"); err != nil || f.has(t, "idx_a") {
		t.Fatalf("after the check of action %d: %v", first, err)
	}
}

// A finding that claims a copy without naming it (lint, tuning, a 2.7
// record) gets one from the catalog, or is refused.
func TestIndexDropCheck_ClaimWithoutAName(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_b ON public.orders (status)")
	id := f.finding(t, "schema_lint:lint_overlapping_index", "idx_b", "{}")
	_, err := f.approve(t, id, "idx_b")
	assertDropRefused(t, f, err, "idx_b", "No other index does the work of `idx_b`")
	mustExec(t, f.pool, t.Context(), "CREATE INDEX idx_wide ON public.orders (status, code)")
	actionID, err := f.approve(t, id, "idx_b")
	if err != nil || f.has(t, "idx_b") {
		t.Fatalf("drop = %v", err)
	}
	var kept string
	if err := f.pool.QueryRow(t.Context(), `SELECT before_state ->> 'kept_index'
		FROM sage.action_log WHERE id = $1`, actionID).Scan(&kept); err != nil ||
		kept != "public.idx_wide" {
		t.Fatalf("kept_index = %q (%v), want public.idx_wide", kept, err)
	}
}

// Default installs have a pool of two connections. The lease holds one and
// the drop the other, so every check runs on the session that drops.
func TestIndexDropCheck_PoolOfTwoConnections(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)")
	cfg := f.pool.Config()
	cfg.MaxConns = 2
	small, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	conf := config.DefaultConfig()
	conf.Trust.Level = "advisory"
	e := New(small, conf, time.Time{}, nopLog)
	withTestStandingGate(e)
	e.indexDropHooks.beforeDrop = func(ctx context.Context) error {
		_, err := f.pool.Exec(ctx, "DROP INDEX public.idx_a")
		return err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	operator := 1
	id := f.finding(t, "duplicate_index", "idx_b", dropA)
	_, err = e.ExecuteManual(ctx, id, dropStatement("idx_b"),
		indexDef(t, ctx, f.pool, "idx_b")+";", &operator)
	if !errors.Is(err, ErrDropUndone) || !f.has(t, "idx_b") {
		t.Fatalf("drop with two connections = %v (idx_b %t)", err, f.has(t, "idx_b"))
	}
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}
