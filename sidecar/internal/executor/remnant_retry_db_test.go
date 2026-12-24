package executor

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCleanupSurvivesWriterWithoutRepeatingTheBuild(t *testing.T) {
	f := newRemnantFixture(t, 400)
	name := f.bare + "_a"
	sql := "CREATE INDEX CONCURRENTLY " + name + " ON " + f.table + " (a)"
	release := holdLock(t, f.ctx, f.pool, f.table, "ROW EXCLUSIVE")
	done := make(chan struct{})
	go func() { defer close(done); time.Sleep(1500 * time.Millisecond); release() }()
	state := map[string]any{}
	err := f.exec.runManualSQL(f.ctx, 1, sql, nil, nil, ActionPolicyDecision{}, state)
	<-done
	if !errors.Is(err, ErrLockNotAvailable) || !strings.Contains(err.Error(), name) {
		t.Fatalf("expected original lock error and object name: %v", err)
	}
	if got := cleanupOf(t, state); got.Outcome != remnantDropped || len(got.Indexes) != 1 {
		t.Fatalf("cleanup after writer: %+v", got)
	}
	if exists, _, _ := f.index("public." + name); exists {
		t.Fatal("index left after failed build")
	}
}

func TestNextBuildCleansOnlyTheRecordedObject(t *testing.T) {
	f := newRemnantFixture(t, 1000)
	name := f.bare + "_r"
	oid := f.invalidRemnant(name)
	sql := "CREATE INDEX CONCURRENTLY " + name + " ON " + f.table + " (a)"
	tableOID := int64(0)
	if err := f.pool.QueryRow(f.ctx,
		"SELECT to_regclass($1)::bigint", f.table).Scan(&tableOID); err != nil {
		t.Fatal(err)
	}
	record := func(id int64) {
		_, err := f.pool.Exec(f.ctx, `INSERT INTO sage.action_log
       (action_type,sql_executed,outcome,before_state) VALUES ('create_index',$1,'failed',
       jsonb_build_object('remnant_cleanup',jsonb_build_object('outcome','remnant_cleanup_failed',
       'indexes',jsonb_build_array(jsonb_build_object('name',$2::text,'oid',$3::bigint,
       'table_oid',$4::bigint,'outcome','remnant_cleanup_failed')))))`,
			sql, `"public"."`+name+`"`, id, tableOID)
		if err != nil {
			t.Fatal(err)
		}
	}
	record(oid + 1)
	if err := f.exec.refuseUnboundRemnant(f.ctx, sql); err == nil {
		t.Fatal("wrong OID accepted")
	}
	if _, _, got := f.index("public." + name); got != oid {
		t.Fatal("wrong object removed")
	}
	record(oid)
	if err := f.exec.refuseUnboundRemnant(f.ctx, sql); err != nil {
		t.Fatalf("recorded: %v", err)
	}
	if exists, _, _ := f.index("public." + name); exists {
		t.Fatal("recorded remnant left")
	}
}
