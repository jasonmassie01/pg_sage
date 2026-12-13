package lockqueue

import (
	"strings"
	"testing"
)

// Instrument replaces every pg_blocking_pids() call, qualified or not,
// and the pg_stat_clear_snapshot() call, and nothing else.
func TestInstrument_ReplacesTheLockReadsAndTheClear(t *testing.T) {
	got := Instrument(t, "SELECT pg_catalog.pg_blocking_pids(a.pid), pg_blocking_pids(2), "+
		"pg_catalog.pg_stat_clear_snapshot(), x_pg_blocking_pids(1) FROM a")
	want := "SELECT public.lockqueue_blocking_pids(a.pid), public.lockqueue_blocking_pids(2), " +
		"public.lockqueue_stat_clear_snapshot(), x_pg_blocking_pids(1) FROM a"
	if got != want {
		t.Fatalf("Instrument =\n %s\nwant\n %s", got, want)
	}
	if got := Instrument(t, "SELECT pg_stat_clear_snapshot()"); got !=
		"SELECT public.lockqueue_stat_clear_snapshot()" {
		t.Fatalf("Instrument of the clear alone = %s", got)
	}
}

// Invalid input: SQL with nothing to trace fails the test, naming it.
func TestInstrument_RefusesSQLWithNothingToTrace(t *testing.T) {
	for _, sql := range []string{"", "SELECT 1", "SELECT pg_blocking_pids", "SELECT x()"} {
		fatals, _ := runFatal(func(tb testing.TB) { Instrument(tb, sql) })
		if len(fatals) != 1 || !strings.Contains(fatals[0], "calls neither pg_blocking_pids()") {
			t.Errorf("Instrument(%q) fatals = %q, want one refusal", sql, fatals)
		}
	}
}

// callLog keeps the pids of lockqueue_blocking_pids notices only.
func TestCallLog_KeepsOnlyTheWrappersPids(t *testing.T) {
	var c callLog
	for _, msg := range []string{"lockqueue_blocking_pids 42", "other 7",
		"lockqueue_blocking_pids x", "lockqueue_blocking_pids 0", ""} {
		c.note(msg)
	}
	if got := c.pids(); len(got) != 2 || got[0] != 42 || got[1] != 0 {
		t.Fatalf("pids = %v, want [42 0]", got)
	}
}
