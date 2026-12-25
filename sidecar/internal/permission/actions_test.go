package permission_test

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/permission"
)

// registry is executor.contractRegistry at commit 11cf1aff3, in its order.
var registry = []string{"analyze_table", "alter_system_guc", "alter_database_guc",
	"diagnose_lock_blockers", "diagnose_runaway_query", "diagnose_connection_exhaustion",
	"diagnose_wal_replication", "diagnose_standby_conflicts",
	"prepare_sequence_capacity_migration", "cancel_backend", "terminate_backend",
	"vacuum_table", "diagnose_freeze_blockers", "set_table_autovacuum",
	"diagnose_vacuum_pressure", "plan_bloat_remediation", "reindex_concurrently",
	"prepare_query_rewrite", "promote_role_work_mem", "set_role_timeout",
	"set_role_connection_limit", "retire_query_hint", "apply_query_hint",
	"investigate_query_plan", "create_statistics", "set_column_statistics",
	"prepare_parameterized_query", "retention_delete", "revert_created_index",
	"restore_dropped_index", "replace_index", "revert_created_statistics",
	"guard_role_ensure", "guard_role_retire", "guard_freeze", "guard_kill",
	"guard_unfreeze", "guard_grant", "guard_revoke", "revoke_public_grant",
	"enable_row_level_security", "create_index_concurrently", "drop_unused_index",
	"alter_table", "ddl_preflight"}

// everyFact is the strongest case for a change: all its facts are shown.
var everyFact = permission.Facts{NotUnique: true, Concurrently: true, KeepsCleanup: true,
	IdleTransaction: true}

// place is an input for the action in which nothing else stands in the way.
func place(t *testing.T, name string, f permission.Facts) permission.Input {
	t.Helper()
	a, ok := permission.ForChange(name, f)
	if !ok {
		t.Fatalf("%s has no place", name)
	}
	in := calm(permission.ActFor, a.Kind)
	in.Purpose, in.Hazard = a.Purpose, a.Hazard
	return in
}

// TestEveryActionHasAPlace also names the only actions that can run alone.
func TestEveryActionHasAPlace(t *testing.T) {
	alone := map[string]bool{"analyze_table": true, "vacuum_table": true,
		"set_table_autovacuum": true, "create_statistics": true,
		"set_column_statistics": true, "create_index_concurrently": true}
	for _, name := range registry {
		in := place(t, name, everyFact)
		runs := permission.Decide(in).Verdict == permission.Run
		if in.Purpose == permission.Change && runs != alone[name] {
			t.Errorf("%s: runs alone = %v, want %v", name, runs, alone[name])
		}
	}
	if len(registry) != 45 {
		t.Errorf("%d actions, want 45", len(registry))
	}
}

func TestUnknownActionAsks(t *testing.T) {
	a, ok := permission.ForAction("drop_database")
	in := calm(permission.ActFor, a.Kind)
	in.Purpose = a.Purpose
	if d := permission.Decide(in); ok || d.Reason != permission.KindUnknown {
		t.Errorf("unknown action: ok=%v, %s/%s", ok, d.Verdict, d.Reason)
	}
}

// TestNoUndoAlwaysAsks: what cannot be undone asks, also with every permission
// and opt-in, except the three named cases.
func TestNoUndoAlwaysAsks(t *testing.T) {
	alone := map[string]bool{"vacuum_table": true, "analyze_table": true,
		"terminate_backend": true}
	for _, name := range []string{"vacuum_table", "analyze_table", "terminate_backend",
		"cancel_backend", "reindex_concurrently", "retention_delete", "alter_table",
		"guard_kill"} {
		in := place(t, name, everyFact)
		in.StuckWorkOK = true
		if runs := permission.Decide(in).Verdict == permission.Run; runs != alone[name] {
			t.Errorf("%s: runs alone = %v, want %v", name, runs, alone[name])
		}
	}
	in := place(t, "terminate_backend", everyFact)
	if d := permission.Decide(in); d.Reason != permission.StuckWorkOff {
		t.Errorf("ending an idle session without the opt-in: %s/%s", d.Verdict, d.Reason)
	}
}

// TestFactsOfAChange walks every action with every combination of facts. An
// index is added alone only if it is not UNIQUE and is built CONCURRENTLY.
func TestFactsOfAChange(t *testing.T) {
	needs := map[string]func(permission.Facts) bool{
		"create_index_concurrently": func(f permission.Facts) bool {
			return f.NotUnique && f.Concurrently
		},
		"set_table_autovacuum": func(f permission.Facts) bool { return f.KeepsCleanup },
		"terminate_backend":    func(f permission.Facts) bool { return f.IdleTransaction },
	}
	for _, name := range registry {
		best := place(t, name, everyFact)
		best.StuckWorkOK = true
		for bits := range 16 {
			f := permission.Facts{NotUnique: bits&1 != 0, Concurrently: bits&2 != 0,
				KeepsCleanup: bits&4 != 0, IdleTransaction: bits&8 != 0}
			in := place(t, name, f)
			in.StuckWorkOK = true
			got, want := permission.Decide(in), permission.Decide(best).Verdict
			if shown, ok := needs[name]; ok && !shown(f) {
				want = permission.Ask
			}
			if got.Verdict != want {
				t.Errorf("%s with %+v: %s (%s), want %s", name, f, got.Verdict, got.Reason, want)
			}
		}
	}
}

// TestIndexReasons: the person reads why this index is not an ordinary one.
func TestIndexReasons(t *testing.T) {
	for name, c := range map[string]struct {
		action string
		facts  permission.Facts
		want   permission.Reason
	}{
		"unique": {"create_index_concurrently", permission.Facts{Concurrently: true},
			permission.AlwaysAsks},
		"on a partitioned table": {"create_index_concurrently",
			permission.Facts{NotUnique: true}, permission.AsksBlocks},
		"rebuilt":         {"reindex_concurrently", everyFact, permission.AsksNoUndo},
		"replaced":        {"replace_index", everyFact, permission.AlwaysAsks},
		"cleanup back on": {"set_table_autovacuum", permission.Facts{}, permission.AsksNoUndo},
	} {
		d := permission.Decide(place(t, c.action, c.facts))
		if d.Verdict != permission.Ask || d.Reason != c.want {
			t.Errorf("%s: %s/%s, want ask/%s", name, d.Verdict, d.Reason, c.want)
		}
	}
}
