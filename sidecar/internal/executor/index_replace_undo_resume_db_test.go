package executor

import (
	"context"
	"errors"
	"testing"
	"time"
)

// exec-attempts-02: a process killed during a replacement's undo leaves
// its recovery attempt open (indeterminate). The next resume continues the
// same undo under that attempt instead of refusing on the open key forever.
func TestIndexReplaceUndoResumesUnderOpenRecoveryAttempt(t *testing.T) {
	f := newReplaceFixture(t, "b")
	id, err := f.run()
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if exists, _ := f.index(f.oldIndex); exists {
		t.Fatal("setup: the replacement drops the old index")
	}
	f.setState(replaceRollbackRecreating)
	f.rollingBackWithAttempts(id)
	// The crashed undo had opened its attempt exactly as the undo does.
	crashed := f.restarted()
	rec, err := crashed.loadReplaceByAction(f.ctx, id)
	if err != nil {
		t.Fatalf("load replacement: %v", err)
	}
	s, err := crashed.replaceRecoveryEffect(f.ctx, &rec, false, ActionPolicyDecision{})
	if err != nil {
		t.Fatalf("undo effect: %v", err)
	}
	if _, err := crashed.beginEffect(recoveryContext(f.ctx), s); err != nil {
		t.Fatalf("open the crashed undo's attempt: %v", err)
	}
	if err := f.restarted().ResumeIndexReplaces(f.ctx); err != nil {
		t.Fatalf("resume under the open recovery attempt: %v", err)
	}
	f.assertRolledBack(id)
	var n int
	var state string
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) OVER (), state
		FROM sage.execution_attempt WHERE source_action_id = $1
		AND effect_kind = 'recovery'`, id).Scan(&n, &state); err != nil {
		t.Fatalf("read recovery attempts: %v", err)
	}
	if n != 1 || state != "recorded" {
		t.Fatalf("recovery attempts = %d, state %q; want one recorded", n, state)
	}
}

// An open recovery attempt for a different operation is not this undo:
// the resume refuses it rather than running under someone else's fence.
func TestIndexReplaceUndoRefusesAForeignOpenRecoveryAttempt(t *testing.T) {
	f := newReplaceFixture(t, "b")
	id, err := f.run()
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	f.setState(replaceRollbackRecreating)
	f.rollingBackWithAttempts(id)
	crashed := f.restarted()
	rec, err := crashed.loadReplaceByAction(f.ctx, id)
	if err != nil {
		t.Fatalf("load replacement: %v", err)
	}
	// The soft drop's re-create is a different operation on the same key.
	s, err := crashed.replaceRecoveryEffect(f.ctx, &rec, true, ActionPolicyDecision{})
	if err != nil {
		t.Fatalf("undo effect: %v", err)
	}
	if _, err := crashed.beginEffect(recoveryContext(f.ctx), s); err != nil {
		t.Fatalf("open a foreign attempt: %v", err)
	}
	if err := f.restarted().ResumeIndexReplaces(f.ctx); err == nil {
		t.Fatal("a foreign open recovery attempt must refuse the undo")
	}
	if exists, _ := f.index(f.oldIndex); exists {
		t.Fatal("nothing runs under a foreign attempt")
	}
	if a := f.action(id); a.outcome != "rolling_back" {
		t.Fatalf("action outcome = %q, want rolling_back", a.outcome)
	}
}

// A process killed while its undo re-created the old index leaves that
// build's INVALID index under the old name (its OID captured on the row).
// While a build may still run on it the resume waits; after, it drops the
// remnant it can prove is its own and re-creates the old index.
func TestIndexReplaceUndoResumeReplacesItsOwnInvalidRecreate(t *testing.T) {
	f := newReplaceFixture(t, "b")
	id, err := f.run()
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	f.setState(replaceRollbackRecreating)
	f.rollingBackWithAttempts(id)
	crashed := f.restarted()
	rec, err := crashed.loadReplaceByAction(f.ctx, id)
	if err != nil {
		t.Fatalf("load replacement: %v", err)
	}
	s, err := crashed.replaceRecoveryEffect(f.ctx, &rec, false, ActionPolicyDecision{})
	if err != nil {
		t.Fatalf("undo effect: %v", err)
	}
	if _, err := crashed.beginEffect(recoveryContext(f.ctx), s); err != nil {
		t.Fatalf("open the crashed undo's attempt: %v", err)
	}
	// The killed re-create: a unique build over duplicates stays INVALID.
	_, _ = f.pool.Exec(f.ctx, "CREATE UNIQUE INDEX CONCURRENTLY "+f.bare+"_a ON "+
		f.table+" (a)")
	if exists, valid := f.index(f.oldIndex); !exists || valid {
		t.Fatalf("setup: INVALID re-create exists=%v valid=%v", exists, valid)
	}
	var oid int64
	if err := f.pool.QueryRow(f.ctx, "SELECT to_regclass($1)::oid::bigint",
		f.oldIndex).Scan(&oid); err != nil {
		t.Fatalf("remnant oid: %v", err)
	}
	crashed.recordUndoBuildOID(f.ctx, rec.ID, oid)
	f.assertUndoWaitsForBuild(oid, id)
	if err := f.restarted().ResumeIndexReplaces(f.ctx); err != nil {
		t.Fatalf("resume after the build ended: %v", err)
	}
	f.assertRolledBack(id)
}

// assertUndoWaitsForBuild holds the remnant handler's lock on oid, as a
// build still running on it would, and checks that the resume leaves the
// remnant, the attempt and the action as they are.
func (f *replaceFixture) assertUndoWaitsForBuild(oid, id int64) {
	f.t.Helper()
	conn, err := f.pool.Acquire(f.ctx)
	if err != nil {
		f.t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	key := remnantLockNamespace<<32 | oid
	if _, err := conn.Exec(f.ctx, "SELECT pg_advisory_lock($1)", key); err != nil {
		f.t.Fatalf("hold the remnant lock: %v", err)
	}
	defer func() { _, _ = conn.Exec(f.ctx, "SELECT pg_advisory_unlock($1)", key) }()
	err = f.restarted().ResumeIndexReplaces(f.ctx)
	if !errors.Is(err, ErrIndeterminate) {
		f.t.Fatalf("resume while a build may run = %v, want indeterminate", err)
	}
	if exists, valid := f.index(f.oldIndex); !exists || valid {
		f.t.Fatalf("the remnant is kept while locked: exists=%v valid=%v", exists, valid)
	}
	if r := f.row(); r.state != replaceRollbackRecreating {
		f.t.Fatalf("state = %q, want rollback_recreating", r.state)
	}
	if a := f.action(id); a.outcome != "rolling_back" {
		f.t.Fatalf("action outcome = %q, want rolling_back", a.outcome)
	}
}

// The undo's re-create records its OID only while the row is in an undo
// state; a completed replacement keeps the OID it was approved with.
func TestRecordUndoBuildOIDOnlyDuringTheUndo(t *testing.T) {
	f := newReplaceFixture(t, "b")
	if _, err := f.run(); err != nil {
		t.Fatalf("replace: %v", err)
	}
	read := func() (id, oid int64) {
		if err := f.pool.QueryRow(f.ctx, `SELECT id, old_index_oid FROM sage.index_replace
			WHERE table_name = $1`, f.table).Scan(&id, &oid); err != nil {
			t.Fatalf("read row: %v", err)
		}
		return id, oid
	}
	rowID, approved := read()
	f.exec.recordUndoBuildOID(f.ctx, rowID, approved+7)
	if _, oid := read(); oid != approved {
		t.Fatalf("completed row OID = %d, want %d", oid, approved)
	}
	for _, state := range []string{replaceRollbackRecreating, replaceOldRestoring} {
		f.setState(state)
		f.exec.recordUndoBuildOID(f.ctx, rowID, approved+11)
		if _, oid := read(); oid != approved+11 {
			t.Fatalf("%s row OID = %d, want %d", state, oid, approved+11)
		}
		f.exec.recordUndoBuildOID(f.ctx, rowID, approved)
	}
}

// rollingBackWithAttempts marks the action as being rolled back and
// removes its recovery attempts when the test ends.
func (f *replaceFixture) rollingBackWithAttempts(id int64) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, `UPDATE sage.action_log SET outcome = 'rolling_back'
		WHERE id = $1`, id); err != nil {
		f.t.Fatalf("mark rolling back: %v", err)
	}
	f.t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM sage.execution_attempt
			WHERE source_action_id = $1`, id)
	})
}

// The undo's real re-create records the OID its build registers while the
// build runs, so a crash mid-build leaves an INVALID old-name index the
// resume can prove is its own. A writer held open keeps the build waiting
// after it registered the index.
func TestIndexReplaceUndoRecreateRecordsItsBuildOID(t *testing.T) {
	f := newReplaceFixture(t, "b")
	id, err := f.run()
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	f.setState(replaceRollbackRecreating)
	f.rollingBackWithAttempts(id)
	writer, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatalf("begin writer: %v", err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(f.ctx, "INSERT INTO "+f.table+
		" (id, a, b) VALUES (-1, 1, 1)"); err != nil {
		t.Fatalf("held write: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- f.restarted().ResumeIndexReplaces(f.ctx) }()
	building := f.awaitIndexOID(f.oldIndex, done)
	recorded := f.awaitRecordedOldOID(building)
	if err := writer.Rollback(f.ctx); err != nil {
		t.Fatalf("release the writer: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("resume: %v", err)
	}
	if recorded != building {
		t.Fatalf("old_index_oid = %d while re-creating, want the build's OID %d",
			recorded, building)
	}
	f.assertRolledBack(id)
}

// awaitIndexOID waits until index exists and returns its OID; the resume
// returning first fails the test.
func (f *replaceFixture) awaitIndexOID(index string, done <-chan error) int64 {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var oid int64
		if err := f.pool.QueryRow(f.ctx, "SELECT COALESCE(to_regclass($1)::oid::bigint, 0)",
			index).Scan(&oid); err != nil {
			f.t.Fatalf("read %s: %v", index, err)
		}
		if oid > 0 {
			return oid
		}
		select {
		case err := <-done:
			f.t.Fatalf("resume returned (%v) before the re-create registered", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	f.t.Fatalf("the re-create never registered %s", index)
	return 0
}

// awaitRecordedOldOID waits up to a few seconds for the row's
// old_index_oid to become want and returns the value it last read.
func (f *replaceFixture) awaitRecordedOldOID(want int64) int64 {
	f.t.Helper()
	var got int64
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE(old_index_oid, 0)
			FROM sage.index_replace WHERE table_name = $1`, f.table).Scan(&got); err != nil {
			f.t.Fatalf("read old_index_oid: %v", err)
		}
		if got == want {
			return got
		}
		time.Sleep(50 * time.Millisecond)
	}
	return got
}
