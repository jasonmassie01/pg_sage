//go:build integration

package executor

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/tuner"
)

func retirementDB(t *testing.T) (*pgxpool.Pool, tuner.Retirement) {
	t.Helper()
	db := testdb.NewHintDatabase(t)
	_, err := db.Exec(t.Context(), `CREATE SCHEMA sage;
 CREATE TABLE sage.query_hints(id bigint PRIMARY KEY,queryid bigint,hint_text text,status text);
 INSERT INTO sage.query_hints VALUES (22,123,'SeqScan(o)','retired');
 INSERT INTO hint_plan.hints(query_id,application_name,hints)
 VALUES(123,'','SeqScan(o)'),(123,'app','IndexScan(o)')`)
	if err != nil {
		t.Fatal(err)
	}
	r := tuner.Retirement{QueryID: 123, Hint: "SeqScan(o)", Status: "retired", Record: 22}
	err = db.QueryRow(t.Context(), `SELECT q.xmin::text,h.xmin::text||':'||h.ctid::text
 FROM sage.query_hints q,hint_plan.hints h WHERE h.application_name=''`).
		Scan(&r.Revision, &r.Installed)
	if err != nil || r.Installed == "" || r.Revision == "" {
		t.Fatalf("identity %+v %v", r, err)
	}
	return db, r
}

func TestRetirementDeleteAndReviewedUndo(t *testing.T) {
	db, r := retirementDB(t)
	ctx := t.Context()
	del := tuner.BuildDeleteSQL(r.QueryID, r.Hint)
	ins := tuner.BuildInsertSQL(r.QueryID, r.Hint)
	if err := ExecInTransaction(ctx, db, del, time.Second, retirementGuard(r, false)); err != nil {
		t.Fatal(err)
	}
	assertHintCount(t, db, 1, "retired")
	broken := r
	broken.Status = "broken"
	if err := ExecInTransaction(ctx, db, ins, time.Second, retirementGuard(broken, true)); err == nil ||
		!strings.Contains(err.Error(), "broken hint") {
		t.Fatalf("broken restore %v", err)
	}
	assertHintCount(t, db, 1, "retired")
	if err := ExecInTransaction(ctx, db, ins, time.Second, retirementGuard(r, true)); err != nil {
		t.Fatal(err)
	}
	assertHintCount(t, db, 2, "active")
	if err := ExecInTransaction(ctx, db, del, time.Second, retirementGuard(r, false)); !errors.Is(err, errTargetChanged) {
		t.Fatalf("replayed retirement %v", err)
	}
	assertHintCount(t, db, 2, "active")
}

func TestRetirementRefusesReplacementWithIdenticalText(t *testing.T) {
	db, r := retirementDB(t)
	ctx := t.Context()
	if _, err := db.Exec(ctx, `UPDATE hint_plan.hints SET hints=hints WHERE application_name=''`); err != nil {
		t.Fatal(err)
	}
	del := tuner.BuildDeleteSQL(r.QueryID, r.Hint)
	if err := ExecInTransaction(ctx, db, del, time.Second, retirementGuard(r, false)); !errors.Is(err, errTargetChanged) {
		t.Fatalf("replacement deleted %v", err)
	}
	assertHintCount(t, db, 2, "retired")
}

func assertHintCount(t *testing.T, db *pgxpool.Pool, n int, status string) {
	t.Helper()
	var got int
	var state string
	var own bool
	err := db.QueryRow(t.Context(), `SELECT count(*),
 (SELECT status FROM sage.query_hints WHERE id=22),
 bool_or(application_name='app' AND hints='IndexScan(o)') FROM hint_plan.hints`).
		Scan(&got, &state, &own)
	if err != nil || n != got || state != status || !own {
		t.Fatalf("rows %d state %s retained %v err %v", got, state, own, err)
	}
}
